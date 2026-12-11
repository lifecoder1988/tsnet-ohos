package engine

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Engine owns the embedded tsnet node and authenticated loopback HTTP CONNECT
// + SOCKS5 proxies for a HarmonyOS application process.
type Engine struct {
	cfg           Config
	proxyUser     string
	httpTransport *http.Transport
	directDialer  DialFunc

	engineCtx    context.Context
	engineCancel context.CancelFunc

	recoverMu sync.Mutex

	mu              sync.Mutex
	proxyPass       string
	proxyRealm      string
	state           State
	node            Node
	nodeReady       bool
	nodeStarting    chan struct{}
	nodeStartCancel context.CancelFunc
	nodeStartErr    error
	paused          bool
	closed          bool
	lastError       string
	lastAuthURL     string
	httpLn          net.Listener
	httpServer      *http.Server
	httpServing     bool
	socks5Ln        net.Listener
	socks5Serving   bool
	forwards        map[string]*portForward
	lastAuthEvent   string

	connSem     chan struct{}
	connMu      sync.Mutex
	activeConns map[net.Conn]struct{}
	wg          sync.WaitGroup
}

// New creates a configured Engine with per-launch random loopback proxy credentials
// and a per-launch random HTTP Basic authentication realm.
func New(cfg Config) (*Engine, error) {
	norm, err := cfg.normalized()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(norm.StateDir, 0o700); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}
	proxyPass, err := randomHex(24)
	if err != nil {
		return nil, fmt.Errorf("generate proxy password: %w", err)
	}
	proxyRealmHex, err := randomHex(8)
	if err != nil {
		return nil, fmt.Errorf("generate proxy realm: %w", err)
	}

	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if strings.TrimSpace(norm.CustomRootCAPEM) != "" {
		pool, poolErr := x509.SystemCertPool()
		if poolErr != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(norm.CustomRootCAPEM)) {
			return nil, errors.New("customRootCaPem contains no valid PEM certificates")
		}
		tlsCfg.RootCAs = pool
	}

	engCtx, engCancel := context.WithCancel(context.Background())
	e := &Engine{
		cfg:          norm,
		proxyUser:    DefaultProxyUsername,
		proxyPass:    proxyPass,
		proxyRealm:   "tsnet-" + proxyRealmHex,
		state:        StateStopped,
		engineCtx:    engCtx,
		engineCancel: engCancel,
		forwards:     make(map[string]*portForward),
		connSem:      make(chan struct{}, norm.MaxConnections),
		activeConns:  make(map[net.Conn]struct{}),
	}

	if norm.DirectDialer != nil {
		e.directDialer = norm.DirectDialer
	} else {
		d := &net.Dialer{
			Timeout:   norm.DialTimeout,
			KeepAlive: 30 * time.Second,
			Control:   e.directDialControl,
		}
		e.directDialer = d.DialContext
	}

	e.httpTransport = &http.Transport{
		DialContext:           e.Dial,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSClientConfig:       tlsCfg,
	}
	return e, nil
}

// Start binds the loopback proxy listeners and brings up the embedded tsnet node.
// Start blocks until tsnet.Up() finishes, ctx expires, or Engine.StartTimeout elapses.
func (e *Engine) Start(ctx context.Context) (StatusSnapshot, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return StatusSnapshot{}, ErrEngineClosed
	}
	e.paused = false
	needHTTP := e.httpLn == nil
	needSocks := *e.cfg.EnableSocks5 && e.socks5Ln == nil
	e.mu.Unlock()

	if needHTTP {
		if err := e.startHTTPProxy(""); err != nil {
			return StatusSnapshot{}, fmt.Errorf("listen http proxy: %w", err)
		}
	}
	if needSocks {
		if err := e.startSocks5Proxy(""); err != nil {
			_ = e.closeProxiesOnly()
			return StatusSnapshot{}, fmt.Errorf("listen socks5 proxy: %w", err)
		}
	}

	if err := e.ensureNodeReady(ctx); err != nil {
		return e.Status(), err
	}
	return e.Status(), nil
}

// Status returns a snapshot of the current engine state and proxy endpoints.
func (e *Engine) Status() StatusSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.statusLocked()
}

func (e *Engine) statusLocked() StatusSnapshot {
	snap := StatusSnapshot{
		State:         e.state,
		Hostname:      e.cfg.Hostname,
		ProxyUsername: e.proxyUser,
		ProxyPassword: e.proxyPass,
		ProxyRealm:    e.proxyRealm,
		AuthURL:       e.lastAuthURL,
		LastError:     e.lastError,
	}
	if e.httpLn != nil {
		snap.HTTPProxyAddr = e.httpLn.Addr().String()
	}
	if e.socks5Ln != nil {
		snap.SOCKS5ProxyAddr = e.socks5Ln.Addr().String()
	}
	if e.node != nil {
		info := e.node.Info()
		if len(info.TailnetIPs) > 0 {
			snap.TailnetIP = info.TailnetIPs[0]
			snap.TailnetIPs = info.TailnetIPs
		}
		snap.MagicDNSSuffix = info.MagicDNSSuffix
		if info.AuthURL != "" {
			snap.AuthURL = info.AuthURL
		}
		if len(info.Peers) > 0 {
			snap.Peers = info.Peers
		}
		if len(info.Health) > 0 {
			snap.Health = info.Health
		}
	}
	snap.Forwards = e.forwardsLocked()
	return snap
}

func (e *Engine) emitEvent(ev Event) {
	handler := e.cfg.EventHandler
	if handler == nil {
		return
	}
	if ev.TimestampMs == 0 {
		ev.TimestampMs = time.Now().UnixMilli()
	}
	// Never include proxyPassword in broadcast push events.
	if ev.Status != nil {
		sanitized := *ev.Status
		sanitized.ProxyPassword = ""
		ev.Status = &sanitized
	}
	defer func() {
		if r := recover(); r != nil {
			e.cfg.Logf("recovered panic in EventHandler: %v", r)
		}
	}()
	handler(ev)
}

func (e *Engine) handleNodeUpdate(info NodeInfo) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	authChanged := info.AuthURL != "" && info.AuthURL != e.lastAuthEvent
	if info.AuthURL != "" {
		e.lastAuthURL = info.AuthURL
		e.lastAuthEvent = info.AuthURL
	} else {
		e.lastAuthURL = ""
	}
	snap := e.statusLocked()
	e.mu.Unlock()

	if authChanged {
		e.emitEvent(Event{
			Type:    EventAuthURL,
			AuthURL: info.AuthURL,
			Status:  &snap,
		})
	}
	if len(info.Peers) > 0 {
		e.emitEvent(Event{
			Type:   EventPeersUpdated,
			Peers:  info.Peers,
			Status: &snap,
		})
	}
	if len(info.Health) > 0 {
		e.emitEvent(Event{
			Type:   EventHealthChanged,
			Health: info.Health,
			Status: &snap,
		})
	}
}

func (e *Engine) authFailPenalty() {
	select {
	case <-time.After(100 * time.Millisecond):
	case <-e.engineCtx.Done():
	}
}

func (e *Engine) proxyCreds() (user, pass, realm string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.proxyUser, e.proxyPass, e.proxyRealm
}

func (e *Engine) rotateProxyCredsLocked() {
	if p, err := randomHex(24); err == nil {
		e.proxyPass = p
	}
	if r, err := randomHex(8); err == nil {
		e.proxyRealm = "tsnet-" + r
	}
}

func (e *Engine) isSelfProxyAddr(addr string) bool {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ln := range []net.Listener{e.httpLn, e.socks5Ln} {
		if ln == nil {
			continue
		}
		if lnAP, lErr := netip.ParseAddrPort(ln.Addr().String()); lErr == nil {
			if lnAP.Port() == ap.Port() && ap.Addr().Unmap().IsLoopback() {
				return true
			}
		}
	}
	return false
}

func (e *Engine) directDialControl(_ string, address string, _ syscall.RawConn) error {
	if e.isSelfProxyAddr(address) {
		return errors.New("refusing recursive dial to local tsnet proxy")
	}
	if e.cfg.AllowLoopbackDirect {
		return nil
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil
	}
	ip := ap.Addr().Unmap()
	if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return fmt.Errorf("direct dial to non-routable address %s is blocked", ip)
	}
	return nil
}

// Dial routes addr through tsnet or the host network according to Config.ResolveRoute.
func (e *Engine) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if e.isSelfProxyAddr(addr) {
		return nil, errors.New("refusing recursive dial to local tsnet proxy")
	}

	e.mu.Lock()
	var dynSuffix string
	if e.node != nil {
		dynSuffix = e.node.Info().MagicDNSSuffix
	}
	e.mu.Unlock()

	useTailnet, dialAddr := e.cfg.ResolveRouteWithSuffix(addr, dynSuffix)
	if !useTailnet {
		if e.isSelfProxyAddr(dialAddr) {
			return nil, errors.New("refusing recursive dial to local tsnet proxy")
		}
		return e.directDialer(ctx, network, dialAddr)
	}
	if err := e.ensureNodeReady(ctx); err != nil {
		return nil, fmt.Errorf("tailnet unavailable: %w", err)
	}
	e.mu.Lock()
	node := e.node
	e.mu.Unlock()
	if node == nil {
		return nil, errors.New("tailnet node not initialized")
	}

	dialCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		dialCtx, cancel = context.WithTimeout(ctx, e.cfg.DialTimeout)
		defer cancel()
	}
	return node.Dial(dialCtx, network, dialAddr)
}

// NotifyNetworkChange flushes idle pooled connections, recovers any dead loopback
// listeners, injects a netmon link-change event when already connected (fixing
// GOOS=android's 10-minute polling blind spot), or wakes the node if not ready.
func (e *Engine) NotifyNetworkChange(ctx context.Context) StatusSnapshot {
	if e.httpTransport != nil {
		e.httpTransport.CloseIdleConnections()
	}

	e.mu.Lock()
	if e.closed || e.paused {
		snap := e.statusLocked()
		e.mu.Unlock()
		return snap
	}
	e.mu.Unlock()

	e.ensureProxiesAlive()

	e.mu.Lock()
	node := e.node
	ready := e.nodeReady
	shouldWake := !e.closed && !e.paused && !e.nodeReady
	e.mu.Unlock()

	if ready && node != nil {
		node.NotifyNetworkChange()
	} else if shouldWake {
		_ = e.ensureNodeReady(ctx)
	}
	return e.Status()
}

// Pause puts the embedded tsnet node to sleep and tears down loopback proxy
// listeners so no stale port remains open to port squatting while suspended.
func (e *Engine) Pause() StatusSnapshot {
	e.mu.Lock()
	if e.closed {
		snap := e.statusLocked()
		e.mu.Unlock()
		return snap
	}
	e.paused = true
	e.state = StatePaused
	startCancel := e.nodeStartCancel
	oldNode := e.node
	e.node = nil
	e.nodeReady = false
	httpSrv, httpLn, socksLn := e.detachProxiesLocked()
	fwds := e.detachForwardsLocked()
	snap := e.statusLocked()
	e.mu.Unlock()

	if startCancel != nil {
		startCancel()
	}
	if e.httpTransport != nil {
		e.httpTransport.CloseIdleConnections()
	}
	for _, pf := range fwds {
		_ = pf.ln.Close()
	}
	e.shutdownDetachedProxies(httpSrv, httpLn, socksLn)
	e.closeAllActiveConns()
	if oldNode != nil {
		_ = oldNode.Close()
	}
	e.emitEvent(Event{Type: EventStateChanged, Status: &snap})
	return snap
}

// Resume recreates loopback proxy listeners with freshly rotated credentials
// and reconnects the embedded tsnet node.
func (e *Engine) Resume(ctx context.Context) StatusSnapshot {
	e.mu.Lock()
	if e.closed {
		snap := e.statusLocked()
		e.mu.Unlock()
		return snap
	}
	e.paused = false
	e.mu.Unlock()

	e.ensureProxiesAlive()
	_ = e.ensureNodeReady(ctx)
	return e.Status()
}

// ClearState stops the tsnet node, waits for any in-flight startup to finish,
// scrubs in-memory authKey, and removes persisted tsnet/tmp/cache state.
func (e *Engine) ClearState() error {
	e.mu.Lock()
	startCancel := e.nodeStartCancel
	waitCh := e.nodeStarting
	old := e.node
	e.node = nil
	e.nodeReady = false
	e.lastError = ""
	e.lastAuthURL = ""
	e.cfg.AuthKey = ""
	if !e.paused {
		e.state = StateStopped
	}
	stateDir := e.cfg.StateDir
	e.mu.Unlock()

	if startCancel != nil {
		startCancel()
	}
	if waitCh != nil {
		<-waitCh
	}
	if old != nil {
		_ = old.Close()
	}
	return ClearStateDir(stateDir)
}

// ClearStateDir removes persisted tsnet state and scratch subdirectories under
// a validated stateDir. Safe to invoke even when no Engine instance is running.
func ClearStateDir(stateDir string) error {
	cleaned, err := validateClearDir(stateDir)
	if err != nil {
		return err
	}
	var firstErr error
	for _, sub := range []string{"tsnet", "tmp", "cache"} {
		if rmErr := os.RemoveAll(filepath.Join(cleaned, sub)); rmErr != nil && firstErr == nil {
			firstErr = rmErr
		}
	}
	return firstErr
}

func validateClearDir(stateDir string) (string, error) {
	cfg := Config{StateDir: stateDir}
	norm, err := cfg.normalized()
	if err != nil {
		return "", err
	}
	return norm.StateDir, nil
}

// Close shuts down the tsnet node, loopback proxies, and all tracked tunnels.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.paused = false
	e.state = StateStopped
	e.cfg.AuthKey = ""
	for i := range e.cfg.stateEncryptionKey {
		e.cfg.stateEncryptionKey[i] = 0
	}
	e.cfg.stateEncryptionKey = nil
	startCancel := e.nodeStartCancel
	waitCh := e.nodeStarting
	node := e.node
	e.node = nil
	e.nodeReady = false
	httpSrv, httpLn, socksLn := e.detachProxiesLocked()
	fwds := e.detachForwardsLocked()
	snap := e.statusLocked()
	e.mu.Unlock()

	if startCancel != nil {
		startCancel()
	}
	e.engineCancel()

	if e.httpTransport != nil {
		e.httpTransport.CloseIdleConnections()
	}
	for _, pf := range fwds {
		_ = pf.ln.Close()
	}
	e.shutdownDetachedProxies(httpSrv, httpLn, socksLn)
	e.closeAllActiveConns()

	if waitCh != nil {
		<-waitCh
	}
	var nodeErr error
	if node != nil {
		nodeErr = node.Close()
	}
	e.wg.Wait()
	e.emitEvent(Event{Type: EventStateChanged, Status: &snap})
	return nodeErr
}

func (e *Engine) detachProxiesLocked() (*http.Server, net.Listener, net.Listener) {
	httpSrv := e.httpServer
	httpLn := e.httpLn
	socksLn := e.socks5Ln
	e.httpServer = nil
	e.httpLn = nil
	e.httpServing = false
	e.socks5Ln = nil
	e.socks5Serving = false
	return httpSrv, httpLn, socksLn
}

func (e *Engine) shutdownDetachedProxies(httpSrv *http.Server, httpLn net.Listener, socksLn net.Listener) {
	if httpSrv != nil {
		drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = httpSrv.Shutdown(drainCtx)
		cancel()
		_ = httpSrv.Close()
	}
	if httpLn != nil {
		_ = httpLn.Close()
	}
	if socksLn != nil {
		_ = socksLn.Close()
	}
}

func (e *Engine) closeProxiesOnly() error {
	e.mu.Lock()
	httpSrv, httpLn, socksLn := e.detachProxiesLocked()
	e.mu.Unlock()
	e.shutdownDetachedProxies(httpSrv, httpLn, socksLn)
	return nil
}

func (e *Engine) ensureNodeReady(ctx context.Context) error {
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return ErrEngineClosed
		}
		if e.paused {
			e.mu.Unlock()
			return ErrEnginePaused
		}
		if e.node != nil && e.nodeReady {
			e.mu.Unlock()
			return nil
		}
		if e.nodeStarting != nil {
			waitCh := e.nodeStarting
			e.mu.Unlock()
			return e.waitNodeStart(ctx, waitCh)
		}

		waitCh := make(chan struct{})
		startCtx, startCancel := context.WithTimeout(e.engineCtx, e.cfg.StartTimeout)
		e.nodeStarting = waitCh
		e.nodeStartCancel = startCancel
		e.nodeStartErr = nil
		e.state = StateConnecting
		e.lastError = ""
		e.lastAuthURL = ""
		opts := NodeOptions{
			StateDir:               e.cfg.StateDir,
			Hostname:               e.cfg.Hostname,
			AuthKey:                e.cfg.AuthKey,
			ControlURL:             e.cfg.ControlURL,
			Ephemeral:              e.cfg.Ephemeral,
			ExitNode:               e.cfg.ExitNode,
			ExitNodeAllowLANAccess: e.cfg.ExitNodeAllowLANAccess,
			StateEncryptionKey:     append([]byte(nil), e.cfg.stateEncryptionKey...),
			Logf:                   e.cfg.Logf,
			OnUpdate:               e.handleNodeUpdate,
		}
		factory := e.cfg.NodeFactory
		connectingSnap := e.statusLocked()
		e.mu.Unlock()

		e.emitEvent(Event{Type: EventStateChanged, Status: &connectingSnap})

		// Run node startup in its own goroutine decoupled from the caller's ctx
		// so one cancelled HTTP request cannot poison a shared startup.
		e.safeGo("node-start", func() {
			defer startCancel()

			node, err := factory(opts)
			var info NodeInfo
			if err == nil {
				info, err = node.Start(startCtx)
				if err != nil {
					_ = node.Close()
					node = nil
				}
			}

			var abandonedNode Node
			e.mu.Lock()
			var finalErr error
			if err == nil && !e.closed && !e.paused {
				e.node = node
				e.nodeReady = true
				e.state = StateConnected
				e.lastError = ""
				e.lastAuthURL = info.AuthURL
				// Clear one-time authKey from memory once enrolled unless ephemeral.
				if !e.cfg.Ephemeral {
					e.cfg.AuthKey = ""
				}
				finalErr = nil
			} else {
				abandonedNode = node
				e.node = nil
				e.nodeReady = false
				if e.closed {
					e.state = StateStopped
					finalErr = ErrEngineClosed
				} else if e.paused {
					e.state = StatePaused
					finalErr = ErrEnginePaused
				} else {
					e.state = StateError
					e.lastError = err.Error()
					if info.AuthURL != "" {
						e.lastAuthURL = info.AuthURL
					}
					finalErr = err
				}
			}
			e.nodeStartErr = finalErr
			e.nodeStarting = nil
			e.nodeStartCancel = nil
			finalSnap := e.statusLocked()
			close(waitCh)
			e.mu.Unlock()

			e.emitEvent(Event{Type: EventStateChanged, Status: &finalSnap})

			// Always close abandoned nodes outside e.mu (tsnet.Server.Close can block 5s+).
			if abandonedNode != nil {
				_ = abandonedNode.Close()
			}
		})

		return e.waitNodeStart(ctx, waitCh)
	}
}

func (e *Engine) waitNodeStart(ctx context.Context, waitCh <-chan struct{}) error {
	select {
	case <-waitCh:
		e.mu.Lock()
		err := e.nodeStartErr
		ready := e.nodeReady
		e.mu.Unlock()
		if ready {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("tailnet node did not become ready")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Engine) startHTTPProxy(preferredAddr string) error {
	ln, err := listenLoopbackPreferring(preferredAddr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           e.connectHandler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	e.mu.Lock()
	if e.closed || e.paused || e.httpLn != nil {
		e.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	e.httpLn = ln
	e.httpServer = srv
	e.httpServing = true
	e.mu.Unlock()

	e.safeGo("http-proxy", func() {
		serveErr := srv.Serve(ln)
		e.mu.Lock()
		if e.httpLn == ln {
			e.httpServing = false
		}
		e.mu.Unlock()
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) && !errors.Is(serveErr, net.ErrClosed) {
			e.cfg.Logf("http proxy exited: %v", serveErr)
		}
	})
	return nil
}

func (e *Engine) startSocks5Proxy(preferredAddr string) error {
	ln, err := listenLoopbackPreferring(preferredAddr)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.closed || e.paused || e.socks5Ln != nil {
		e.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	e.socks5Ln = ln
	e.socks5Serving = true
	e.mu.Unlock()

	e.safeGo("socks5-proxy", func() {
		e.serveSocks5(ln)
		e.mu.Lock()
		if e.socks5Ln == ln {
			e.socks5Serving = false
		}
		e.mu.Unlock()
	})
	return nil
}

func (e *Engine) ensureProxiesAlive() {
	e.recoverMu.Lock()
	defer e.recoverMu.Unlock()

	e.mu.Lock()
	if e.closed || e.paused {
		e.mu.Unlock()
		return
	}
	checkedHTTPLn := e.httpLn
	checkedSocksLn := e.socks5Ln
	httpServing := e.httpServing
	socksServing := e.socks5Serving
	socksEnabled := *e.cfg.EnableSocks5
	httpAddr := ""
	if checkedHTTPLn != nil {
		httpAddr = checkedHTTPLn.Addr().String()
	}
	socksAddr := ""
	if checkedSocksLn != nil {
		socksAddr = checkedSocksLn.Addr().String()
	}
	_, _, expectedRealm := e.proxyUser, e.proxyPass, e.proxyRealm
	e.mu.Unlock()

	// Perform network probes strictly outside e.mu.
	httpAlive := httpServing && checkedHTTPLn != nil && probeHTTPProxy(httpAddr, expectedRealm)
	socksAlive := !socksEnabled || (socksServing && checkedSocksLn != nil && probeLoopback(socksAddr))

	if httpAlive && socksAlive {
		return
	}

	e.mu.Lock()
	if e.closed || e.paused {
		e.mu.Unlock()
		return
	}
	var oldHTTPServer *http.Server
	var oldHTTPLn net.Listener
	var oldSocksLn net.Listener
	needHTTP := !httpAlive && e.httpLn == checkedHTTPLn
	needSocks := socksEnabled && !socksAlive && e.socks5Ln == checkedSocksLn

	if needHTTP {
		oldHTTPServer = e.httpServer
		oldHTTPLn = e.httpLn
		e.httpServer = nil
		e.httpLn = nil
		e.httpServing = false
	}
	if needSocks {
		oldSocksLn = e.socks5Ln
		e.socks5Ln = nil
		e.socks5Serving = false
	}
	// Rotate proxy credentials whenever any listener had to be recreated,
	// neutralizing credential harvest from port squatting across OS suspend.
	if needHTTP || needSocks {
		e.rotateProxyCredsLocked()
	}
	e.mu.Unlock()

	if oldHTTPServer != nil {
		_ = oldHTTPServer.Close()
	}
	if oldHTTPLn != nil {
		_ = oldHTTPLn.Close()
	}
	if oldSocksLn != nil {
		_ = oldSocksLn.Close()
	}
	if needHTTP {
		if err := e.startHTTPProxy(""); err != nil {
			e.recordError("rebind http proxy failed: %v", err)
		}
	}
	if needSocks {
		if err := e.startSocks5Proxy(""); err != nil {
			e.recordError("rebind socks5 proxy failed: %v", err)
		}
	}
}

func (e *Engine) recordError(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	e.cfg.Logf("%s", msg)
	e.mu.Lock()
	if !e.closed {
		e.lastError = msg
	}
	e.mu.Unlock()
}

func (e *Engine) acquireConnSlot() bool {
	select {
	case e.connSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (e *Engine) releaseConnSlot() {
	select {
	case <-e.connSem:
	default:
	}
}

func (e *Engine) trackConn(c net.Conn) {
	if c == nil {
		return
	}
	e.connMu.Lock()
	e.activeConns[c] = struct{}{}
	e.connMu.Unlock()
}

func (e *Engine) untrackConn(c net.Conn) {
	if c == nil {
		return
	}
	e.connMu.Lock()
	delete(e.activeConns, c)
	e.connMu.Unlock()
}

func (e *Engine) closeAllActiveConns() {
	e.connMu.Lock()
	conns := make([]net.Conn, 0, len(e.activeConns))
	for c := range e.activeConns {
		conns = append(conns, c)
	}
	e.activeConns = make(map[net.Conn]struct{})
	e.connMu.Unlock()

	for _, c := range conns {
		_ = c.Close()
	}
}

func (e *Engine) safeGo(name string, fn func()) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				e.cfg.Logf("recovered panic in %s: %v", name, r)
			}
		}()
		fn()
	}()
}

func listenLoopbackPreferring(preferredAddr string) (net.Listener, error) {
	if preferredAddr != "" {
		if ln, err := net.Listen("tcp", preferredAddr); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

// probeHTTPProxy verifies not only that the loopback port accepts TCP, but also
// that it answers with our own per-launch random realm (defending against port
// squatting by another local process after OS suspension).
func probeHTTPProxy(addr, expectedRealm string) bool {
	if addr == "" || expectedRealm == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := c.Write([]byte("HEAD http://probe.invalid/ HTTP/1.1\r\nHost: probe.invalid\r\nConnection: close\r\n\r\n")); err != nil {
		return false
	}
	buf := make([]byte, 512)
	n, err := c.Read(buf)
	if n == 0 && err != nil {
		return false
	}
	resp := string(buf[:n])
	return strings.Contains(resp, "407") && strings.Contains(resp, `realm="`+expectedRealm+`"`)
}

func probeLoopback(addr string) bool {
	if addr == "" {
		return false
	}
	c, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func randomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
