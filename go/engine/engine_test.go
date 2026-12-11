package engine

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeNode struct {
	mu       sync.Mutex
	dialed   []string
	targetLn string
	closed   bool
}

func (f *fakeNode) Start(_ context.Context) (NodeInfo, error) {
	return NodeInfo{
		TailnetIPs:     []string{"100.64.0.42", "fd7a:115c:a1e0::42"},
		MagicDNSSuffix: "example.ts.net",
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
	return NodeInfo{
		TailnetIPs:     []string{"100.64.0.42", "fd7a:115c:a1e0::42"},
		MagicDNSSuffix: "example.ts.net",
	}
}

func (f *fakeNode) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func TestConfigResolveRoute(t *testing.T) {
	cfg, err := (Config{
		StateDir:       t.TempDir(),
		RouteSuffixes:  []string{".corp.internal"},
		RouteOverrides: map[string]string{"app.example.com": "100.64.0.10:443"},
	}).normalized()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		target   string
		tailnet  bool
		dialAddr string
	}{
		{"nas.example.ts.net:443", true, "nas.example.ts.net:443"},
		{"100.100.100.100:80", true, "100.100.100.100:80"},
		{"[fd7a:115c:a1e0::1]:443", true, "[fd7a:115c:a1e0::1]:443"},
		{"git.corp.internal:443", true, "git.corp.internal:443"},
		{"app.example.com:443", true, "100.64.0.10:443"},
		{"sub.app.example.com:443", true, "100.64.0.10:443"},
		{"example.org:443", false, "example.org:443"},
		{"192.168.1.1:80", false, "192.168.1.1:80"},
	}

	for _, tc := range cases {
		useTailnet, dialAddr := cfg.ResolveRoute(tc.target)
		if useTailnet != tc.tailnet || dialAddr != tc.dialAddr {
			t.Errorf("ResolveRoute(%q) = (%v, %q), want (%v, %q)", tc.target, useTailnet, dialAddr, tc.tailnet, tc.dialAddr)
		}
	}
}

func TestEngineConnectAndSocks5ProxiesAndRecovery(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if snap.HTTPProxyAddr == "" || snap.SOCKS5ProxyAddr == "" {
		t.Fatalf("expected both HTTP and SOCKS5 proxy addresses: %+v", snap)
	}

	// Unauthenticated HTTP CONNECT must return 407.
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

	// Authenticated HTTP proxy request routes through fakeNode to backend.
	proxyURL := &url.URL{
		Scheme: "http",
		User:   url.UserPassword(snap.ProxyUsername, snap.ProxyPassword),
		Host:   snap.HTTPProxyAddr,
	}
	hc := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	res, err := hc.Get("http://demo.example.ts.net/ping")
	if err != nil {
		t.Fatalf("proxied HTTP GET failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if string(body) != "hello-from-tailnet" {
		t.Fatalf("unexpected proxied body: %q", string(body))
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

	// Simulate OS reclaiming loopback socket in background and verify Resume rebinds it.
	eng.mu.Lock()
	_ = eng.httpLn.Close()
	eng.mu.Unlock()
	resumed := eng.Resume(context.Background())
	if resumed.State != StateConnected || resumed.HTTPProxyAddr == "" {
		t.Fatalf("Resume did not recover listener: %+v", resumed)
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
