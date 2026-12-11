package engine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/ipn"
)

type fakeNode struct {
	mu           sync.Mutex
	dialed       []string
	targetLn     string
	closed       bool
	notifyCount  atomic.Int32
	startBlockCh chan struct{}
	startErr     error
	magicSuffix  string
}

func (f *fakeNode) Start(ctx context.Context) (NodeInfo, error) {
	if f.startBlockCh != nil {
		select {
		case <-f.startBlockCh:
		case <-ctx.Done():
			return NodeInfo{}, ctx.Err()
		}
	}
	if f.startErr != nil {
		return NodeInfo{}, f.startErr
	}
	suffix := f.magicSuffix
	if suffix == "" {
		suffix = "example.ts.net"
	}
	return NodeInfo{
		TailnetIPs:     []string{"100.64.0.42", "fd7a:115c:a1e0::42"},
		MagicDNSSuffix: suffix,
	}, nil
}

func (f *fakeNode) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.dialed = append(f.dialed, addr)
	dest := f.targetLn
	f.mu.Unlock()
	var d net.Dialer
	return d.DialContext(ctx, network, dest)
}

func (f *fakeNode) Info() NodeInfo {
	suffix := f.magicSuffix
	if suffix == "" {
		suffix = "example.ts.net"
	}
	return NodeInfo{
		TailnetIPs:     []string{"100.64.0.42", "fd7a:115c:a1e0::42"},
		MagicDNSSuffix: suffix,
	}
}

func (f *fakeNode) NotifyNetworkChange() {
	f.notifyCount.Add(1)
}

func (f *fakeNode) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func TestConfigValidationAndDeterministicRouting(t *testing.T) {
	cfg, err := (Config{
		StateDir:      t.TempDir(),
		ControlURL:    "https://headscale.example.com",
		RouteSuffixes: []string{".corp.internal"},
		RouteCIDRs:    []string{"10.20.0.0/16"},
		RouteOverrides: map[string]string{
			"example.com":     "100.64.0.1:443",
			"app.example.com": "100.64.0.10:443",
		},
	}).normalized()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		target   string
		suffix   string
		tailnet  bool
		dialAddr string
	}{
		{"nas.example.ts.net:443", "", true, "nas.example.ts.net:443"},
		{"nas.headscale.corp:443", "headscale.corp", true, "nas.headscale.corp:443"},
		{"100.100.100.100:80", "", true, "100.100.100.100:80"},
		{"[fd7a:115c:a1e0::1]:443", "", true, "[fd7a:115c:a1e0::1]:443"},
		{"[fd7a:115c:a1e0::1]", "", true, "[fd7a:115c:a1e0::1]"},
		{"10.20.3.4:5432", "", true, "10.20.3.4:5432"},
		{"git.corp.internal:443", "", true, "git.corp.internal:443"},
		// Deterministic longest-suffix override must always win over parent domain.
		{"app.example.com:443", "", true, "100.64.0.10:443"},
		{"sub.app.example.com:443", "", true, "100.64.0.10:443"},
		{"other.example.com:443", "", true, "100.64.0.1:443"},
		{"example.org:443", "", false, "example.org:443"},
		{"192.168.1.1:80", "", false, "192.168.1.1:80"},
	}

	for _, tc := range cases {
		useTailnet, dialAddr := cfg.ResolveRouteWithSuffix(tc.target, tc.suffix)
		if useTailnet != tc.tailnet || dialAddr != tc.dialAddr {
			t.Errorf("ResolveRouteWithSuffix(%q, %q) = (%v, %q), want (%v, %q)", tc.target, tc.suffix, useTailnet, dialAddr, tc.tailnet, tc.dialAddr)
		}
	}

	// Reject insecure http:// controlUrl unless explicitly opted in.
	if _, err := (Config{StateDir: t.TempDir(), ControlURL: "http://insecure.local"}).normalized(); err == nil {
		t.Fatalf("expected error for insecure http:// controlUrl")
	}
	if _, err := (Config{StateDir: t.TempDir(), ControlURL: "http://insecure.local", AllowInsecureControlURL: true}).normalized(); err != nil {
		t.Fatalf("expected allowInsecureControlUrl=true to allow http://, got: %v", err)
	}
	// Reject invalid route override without port.
	if _, err := (Config{StateDir: t.TempDir(), RouteOverrides: map[string]string{"a.com": "100.64.0.1"}}).normalized(); err == nil {
		t.Fatalf("expected error for route override missing port")
	}
	// Reject relative or traversal stateDir.
	if _, err := (Config{StateDir: "relative/state"}).normalized(); err == nil {
		t.Fatalf("expected error for relative stateDir")
	}
	if _, err := (Config{StateDir: t.TempDir() + "/../escape"}).normalized(); err == nil {
		t.Fatalf("expected error for path traversal stateDir")
	}
}

func TestEngineConnectAndSocks5ProxiesRecoveryAndRotation(t *testing.T) {
	var seenProxyAuth string
	var seenCustomHop string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenProxyAuth = r.Header.Get("Proxy-Authorization")
		seenCustomHop = r.Header.Get("X-Custom-Hop")
		_, _ = w.Write([]byte("hello-from-tailnet"))
	}))
	t.Cleanup(backend.Close)
	backendAddr := strings.TrimPrefix(backend.URL, "http://")

	node := &fakeNode{targetLn: backendAddr}
	eng, err := New(Config{
		StateDir: t.TempDir(),
		Hostname: "ohos-test-node",
		NodeFactory: func(NodeOptions) (Node, error) {
			return node, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	snap, err := eng.Start(context.Background())
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if snap.State != StateConnected || snap.TailnetIP != "100.64.0.42" {
		t.Fatalf("unexpected start snapshot: %+v", snap)
	}
	if snap.HTTPProxyAddr == "" || snap.SOCKS5ProxyAddr == "" || !strings.HasPrefix(snap.ProxyRealm, "tsnet-") {
		t.Fatalf("expected HTTP/SOCKS5 proxy addresses and random realm: %+v", snap)
	}

	// Unauthenticated HTTP CONNECT must return 407 with our random realm.
	rawConn, err := net.DialTimeout("tcp", snap.HTTPProxyAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(rawConn, "CONNECT demo.example.ts.net:80 HTTP/1.1\r\nHost: demo.example.ts.net:80\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(rawConn), &http.Request{Method: http.MethodConnect})
	_ = rawConn.Close()
	if err != nil || resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("expected 407 for unauthenticated CONNECT, got %v (err=%v)", resp, err)
	}
	if !strings.Contains(resp.Header.Get("Proxy-Authenticate"), snap.ProxyRealm) {
		t.Fatalf("expected random realm %q in Proxy-Authenticate, got %q", snap.ProxyRealm, resp.Header.Get("Proxy-Authenticate"))
	}

	// Authenticated HTTP proxy request strips Proxy-Authorization and Connection hop-by-hop headers.
	proxyURL := &url.URL{
		Scheme: "http",
		User:   url.UserPassword(snap.ProxyUsername, snap.ProxyPassword),
		Host:   snap.HTTPProxyAddr,
	}
	hc := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	reqHTTP, _ := http.NewRequest(http.MethodGet, "http://demo.example.ts.net/ping", nil)
	reqHTTP.Header.Set("Connection", "X-Custom-Hop")
	reqHTTP.Header.Set("X-Custom-Hop", "should-be-stripped")
	res, err := hc.Do(reqHTTP)
	if err != nil {
		t.Fatalf("proxied HTTP GET failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(body) != "hello-from-tailnet" {
		t.Fatalf("unexpected proxied body: %q", string(body))
	}
	if seenProxyAuth != "" || seenCustomHop != "" {
		t.Fatalf("expected Proxy-Authorization and hop-by-hop headers stripped, got auth=%q hop=%q", seenProxyAuth, seenCustomHop)
	}

	// Self-loopback dial to own proxy port must be blocked (anti-SSRF / anti-recursion).
	if _, err := eng.Dial(context.Background(), "tcp", snap.HTTPProxyAddr); err == nil {
		t.Fatalf("expected recursive dial to own HTTP proxy to be rejected")
	}

	// Online NotifyNetworkChange must invoke node.NotifyNetworkChange() immediately.
	beforeNotify := node.notifyCount.Load()
	_ = eng.NotifyNetworkChange(context.Background())
	if node.notifyCount.Load() <= beforeNotify {
		t.Fatalf("expected NotifyNetworkChange to invoke node.NotifyNetworkChange() when connected")
	}

	// Authenticated SOCKS5 CONNECT routes through fakeNode to backend.
	sConn, err := net.DialTimeout("tcp", snap.SOCKS5ProxyAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer sConn.Close()
	_, _ = sConn.Write([]byte{0x05, 0x01, 0x02})
	var methodSel [2]byte
	if _, err := io.ReadFull(sConn, methodSel[:]); err != nil || methodSel[1] != 0x02 {
		t.Fatalf("socks5 method selection failed: %v %v", methodSel, err)
	}
	authReq := append([]byte{0x01, byte(len(snap.ProxyUsername))}, []byte(snap.ProxyUsername)...)
	authReq = append(authReq, byte(len(snap.ProxyPassword)))
	authReq = append(authReq, []byte(snap.ProxyPassword)...)
	_, _ = sConn.Write(authReq)
	var authRes [2]byte
	if _, err := io.ReadFull(sConn, authRes[:]); err != nil || authRes[1] != 0x00 {
		t.Fatalf("socks5 auth failed: %v %v", authRes, err)
	}
	targetHost := "socks.example.ts.net"
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(targetHost))}
	req = append(req, []byte(targetHost)...)
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], 80)
	req = append(req, portBytes[:]...)
	_, _ = sConn.Write(req)
	var reply [10]byte
	if _, err := io.ReadFull(sConn, reply[:]); err != nil || reply[1] != 0x00 {
		t.Fatalf("socks5 connect failed: %v %v", reply, err)
	}
	_, _ = io.WriteString(sConn, "GET / HTTP/1.1\r\nHost: socks.example.ts.net\r\nConnection: close\r\n\r\n")
	sResp, err := http.ReadResponse(bufio.NewReader(sConn), nil)
	if err != nil {
		t.Fatalf("socks5 HTTP read failed: %v", err)
	}
	sBody, _ := io.ReadAll(sResp.Body)
	_ = sResp.Body.Close()
	if string(sBody) != "hello-from-tailnet" {
		t.Fatalf("unexpected socks5 body: %q", string(sBody))
	}

	// Pause must transition to StatePaused, tear down loopback listeners, and reject Dial.
	paused := eng.Pause()
	if paused.State != StatePaused || paused.HTTPProxyAddr != "" || paused.SOCKS5ProxyAddr != "" {
		t.Fatalf("expected StatePaused with closed proxies, got: %+v", paused)
	}
	if _, err := eng.Dial(context.Background(), "tcp", "demo.example.ts.net:80"); !errors.Is(err, ErrEnginePaused) {
		t.Fatalf("expected ErrEnginePaused when dialing while paused, got: %v", err)
	}

	// Resume must rebind proxies with freshly rotated password and realm.
	resumed := eng.Resume(context.Background())
	if resumed.State != StateConnected || resumed.HTTPProxyAddr == "" {
		t.Fatalf("Resume did not recover listener: %+v", resumed)
	}
	if resumed.ProxyPassword == snap.ProxyPassword || resumed.ProxyRealm == snap.ProxyRealm {
		t.Fatalf("expected ProxyPassword and ProxyRealm to rotate across Pause/Resume")
	}

	rawAuth := base64.StdEncoding.EncodeToString([]byte(resumed.ProxyUsername + ":" + resumed.ProxyPassword))
	c2, err := net.DialTimeout("tcp", resumed.HTTPProxyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("recovered HTTP proxy unreachable: %v", err)
	}
	_, _ = io.WriteString(c2, "CONNECT demo.example.ts.net:80 HTTP/1.1\r\nHost: demo.example.ts.net:80\r\nProxy-Authorization: Basic "+rawAuth+"\r\n\r\n")
	r2, err := http.ReadResponse(bufio.NewReader(c2), &http.Request{Method: http.MethodConnect})
	_ = c2.Close()
	if err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("recovered CONNECT failed: %v (err=%v)", r2, err)
	}
}

func TestEngineSingleFlightIsolationAndPauseCancel(t *testing.T) {
	blockCh := make(chan struct{})
	var starts atomic.Int32
	eng, err := New(Config{
		StateDir: t.TempDir(),
		Hostname: "race-test",
		NodeFactory: func(NodeOptions) (Node, error) {
			starts.Add(1)
			return &fakeNode{startBlockCh: blockCh}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	// First caller cancels after 30ms; second caller must still succeed when start completes!
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelShort()

	errCh1 := make(chan error, 1)
	errCh2 := make(chan error, 1)
	go func() {
		_, e := eng.Start(shortCtx)
		errCh1 <- e
	}()
	time.Sleep(10 * time.Millisecond)
	go func() {
		_, e := eng.Start(context.Background())
		errCh2 <- e
	}()

	if err1 := <-errCh1; !errors.Is(err1, context.DeadlineExceeded) {
		t.Fatalf("expected first short-deadline caller to time out, got %v", err1)
	}
	close(blockCh)
	if err2 := <-errCh2; err2 != nil {
		t.Fatalf("expected second caller to succeed despite first caller cancelling, got %v", err2)
	}
	if starts.Load() != 1 {
		t.Fatalf("expected single-flight factory invocation count 1, got %d", starts.Load())
	}
}

func TestEngineClearStateWaitsForStartupAndCleansDirs(t *testing.T) {
	dir := t.TempDir()
	tsnetSub := filepath.Join(dir, "tsnet")
	if err := os.MkdirAll(tsnetSub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tsnetSub, "tailscaled.state"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	blockCh := make(chan struct{})
	eng, err := New(Config{
		StateDir: dir,
		Hostname: "clear-test",
		NodeFactory: func(NodeOptions) (Node, error) {
			return &fakeNode{startBlockCh: blockCh}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	startDone := make(chan error, 1)
	go func() {
		_, e := eng.Start(context.Background())
		startDone <- e
	}()
	time.Sleep(20 * time.Millisecond)

	if err := eng.ClearState(); err != nil {
		t.Fatalf("ClearState failed: %v", err)
	}
	if _, statErr := os.Stat(tsnetSub); !os.IsNotExist(statErr) {
		t.Fatalf("expected tsnet state dir removed, statErr=%v", statErr)
	}
	<-startDone
}

func TestEncryptedFileStoreRoundTripAndMigration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tailscaled.state")

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	wrongKey := make([]byte, 32)
	copy(wrongKey, key)
	wrongKey[0] ^= 0xff

	store, err := NewEncryptedFileStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadState("missing"); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("expected ErrStateNotExist, got %v", err)
	}
	secretPayload := []byte(`{"privateKey":"wireguard-super-secret-value"}`)
	if err := store.WriteState(ipn.MachineKeyStateKey, secretPayload); err != nil {
		t.Fatal(err)
	}

	rawOnDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(rawOnDisk, encryptedStateMagic) {
		t.Fatalf("expected encrypted magic header on disk")
	}
	if bytes.Contains(rawOnDisk, []byte("wireguard-super-secret-value")) {
		t.Fatalf("plaintext secret leaked to encrypted state file on disk")
	}

	// Wrong key must fail decryption.
	if _, err := NewEncryptedFileStore(path, wrongKey); err == nil {
		t.Fatalf("expected error opening encrypted state with wrong key")
	}

	// Correct key reads back identical payload, and nil write deletes state.
	reopened, err := NewEncryptedFileStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.ReadState(ipn.MachineKeyStateKey)
	if err != nil || !bytes.Equal(got, secretPayload) {
		t.Fatalf("decrypted state mismatch: got %q, err=%v", string(got), err)
	}
	if err := reopened.WriteState(ipn.MachineKeyStateKey, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReadState(ipn.MachineKeyStateKey); !errors.Is(err, ipn.ErrStateNotExist) {
		t.Fatalf("expected deleted state to return ErrStateNotExist, got %v", err)
	}

	// Transparent legacy plaintext migration.
	legacyPath := filepath.Join(dir, "legacy.state")
	if err := os.WriteFile(legacyPath, []byte(`{"_machinekey":"c2VjcmV0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	migrated, err := NewEncryptedFileStore(legacyPath, key)
	if err != nil {
		t.Fatalf("legacy plaintext open failed: %v", err)
	}
	legacyVal, err := migrated.ReadState(ipn.MachineKeyStateKey)
	if err != nil || string(legacyVal) != "secret" {
		t.Fatalf("unexpected legacy value: %q (err=%v)", string(legacyVal), err)
	}
}

func TestEngineFetchPortForwardAndPushEvents(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("X-Echo-Method", r.Method)
		_, _ = w.Write([]byte("echo:" + string(body)))
	}))
	t.Cleanup(backend.Close)
	backendAddr := strings.TrimPrefix(backend.URL, "http://")

	var eventsMu sync.Mutex
	var events []Event
	var onUpdateCb func(NodeInfo)

	node := &fakeNode{targetLn: backendAddr}
	key := make([]byte, 32)
	_, _ = rand.Read(key)

	eng, err := New(Config{
		StateDir:                 t.TempDir(),
		Hostname:                 "v05-node",
		StateEncryptionKeyBase64: base64.StdEncoding.EncodeToString(key),
		EventHandler: func(ev Event) {
			eventsMu.Lock()
			events = append(events, ev)
			eventsMu.Unlock()
		},
		NodeFactory: func(opts NodeOptions) (Node, error) {
			if len(opts.StateEncryptionKey) != 32 {
				t.Errorf("expected 32-byte StateEncryptionKey, got %d", len(opts.StateEncryptionKey))
			}
			onUpdateCb = opts.OnUpdate
			return node, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if _, err := eng.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// 1. Direct non-invasive Fetch (no proxy configuration needed).
	fResp, err := eng.Fetch(context.Background(), FetchRequest{
		Method:   "POST",
		URL:      "http://api.example.ts.net/v1/echo",
		BodyText: "hello-fetch",
	})
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if fResp.StatusCode != 200 || fResp.BodyText != "echo:hello-fetch" || fResp.Headers["X-Echo-Method"] != "POST" {
		t.Fatalf("unexpected Fetch response: %+v", fResp)
	}

	// 2. OpenForward local loopback TCP port -> Tailnet backend without any proxy handshake.
	fwd, err := eng.OpenForward("db.example.ts.net:80")
	if err != nil {
		t.Fatalf("OpenForward failed: %v", err)
	}
	if fwd.LocalPort <= 0 || fwd.LocalHost != "127.0.0.1" {
		t.Fatalf("unexpected ForwardInfo: %+v", fwd)
	}
	directClient := &http.Client{Timeout: 5 * time.Second}
	res, err := directClient.Post("http://"+fwd.LocalAddr+"/fwd", "text/plain", strings.NewReader("via-forward"))
	if err != nil {
		t.Fatalf("request via OpenForward failed: %v", err)
	}
	resBytes, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(resBytes) != "echo:via-forward" {
		t.Fatalf("unexpected OpenForward body: %q", string(resBytes))
	}
	if err := eng.CloseForward(fwd.ID); err != nil {
		t.Fatalf("CloseForward failed: %v", err)
	}

	// 3. Push events: AuthURL + Peers + verify ProxyPassword is NEVER leaked in pushed events.
	if onUpdateCb == nil {
		t.Fatalf("expected OnUpdate callback passed to NodeOptions")
	}
	onUpdateCb(NodeInfo{
		AuthURL: "https://login.tailscale.com/a/demo123",
		Peers: []PeerSummary{
			{ID: "n1", Hostname: "nas", Online: true, Direct: true, TailnetIPs: []string{"100.64.0.9"}},
		},
		Health: []string{"derp-reconnecting"},
	})

	eventsMu.Lock()
	defer eventsMu.Unlock()
	var sawAuth, sawPeers, sawHealth bool
	for _, ev := range events {
		if ev.Status != nil && ev.Status.ProxyPassword != "" {
			t.Fatalf("ProxyPassword leaked into push event: %+v", ev)
		}
		switch ev.Type {
		case EventAuthURL:
			sawAuth = ev.AuthURL == "https://login.tailscale.com/a/demo123"
		case EventPeersUpdated:
			sawPeers = len(ev.Peers) == 1 && ev.Peers[0].Direct
		case EventHealthChanged:
			sawHealth = len(ev.Health) == 1
		}
	}
	if !sawAuth || !sawPeers || !sawHealth {
		t.Fatalf("missing expected push events: auth=%v peers=%v health=%v", sawAuth, sawPeers, sawHealth)
	}
}
