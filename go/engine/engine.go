package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Engine owns the embedded tsnet node and authenticated loopback HTTP CONNECT
// + SOCKS5 proxies for a HarmonyOS application process.
type Engine struct {
	cfg           Config
	proxyUser     string
	proxyPass     string
	httpTransport *http.Transport

	mu            sync.Mutex
	state         State
	node          Node
	nodeReady     bool
	nodeStarting  chan struct{}
	nodeStartErr  error
	paused        bool
	closed        bool
	lastError     string
	httpLn        net.Listener
	httpServer    *http.Server
	httpServing   bool
	socks5Ln      net.Listener
	socks5Serving bool
}

// New creates a configured Engine with per-launch random loopback proxy credentials.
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

	e := &Engine{
		cfg:       norm,
		proxyUser: DefaultProxyUsername,
		proxyPass: proxyPass,
		state:     StateStopped,
	}
	e.httpTransport = &http.Transport{
		DialContext:         e.Dial,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return e, nil
}

// Start binds the loopback proxy listeners and brings up the embedded tsnet node.
// When waitForUp is true, Start blocks until tsnet.Up() finishes or ctx expires.
func (e *Engine) Start(ctx context.Context) (StatusSnapshot, error) {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return StatusSnapshot{}, errors.New("engine is closed")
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
			_ = e.Close()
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
	}
	return snap
}

// Dial routes addr through tsnet or the host network according to Config.ResolveRoute.
func (e *Engine) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	useTailnet, dialAddr := e.cfg.ResolveRoute(addr)
	if !useTailnet {
		return e.cfg.DirectDialer(ctx, network, dialAddr)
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
	return node.Dial(ctx, network, dialAddr)
}

// NotifyNetworkChange recovers any dead loopback listeners and ensures the
// embedded tsnet node is healthy after a Wi-Fi / 5G transition.
func (e *Engine) NotifyNetworkChange(ctx context.Context) StatusSnapshot {
	e.ensureProxiesAlive()
	e.mu.Lock()
	shouldWake := !e.closed && !e.paused && !e.nodeReady
	e.mu.Unlock()
	if shouldWake {
		_ = e.ensureNodeReady(ctx)
	}
	return e.Status()
}

// Pause puts the embedded tsnet node to sleep when the mobile app enters the
// background while keeping loopback proxy listeners configured.
func (e *Engine) Pause() StatusSnapshot {
	e.mu.Lock()
	if e.closed {
		snap := e.statusLocked()
		e.mu.Unlock()
		return snap
	}
	e.paused = true
	old := e.node
	e.node = nil
	e.nodeReady = false
	e.state = StateStopped
	snap := e.statusLocked()
	e.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return snap
}

// Resume restores loopback listeners reclaimed while suspended and reconnects tsnet.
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

// ClearState stops the tsnet node and removes persisted tsnet state from StateDir.
func (e *Engine) ClearState() error {
	e.mu.Lock()
	old := e.node
	e.node = nil
	e.nodeReady = false
	e.lastError = ""
	e.state = StateStopped
	stateDir := e.cfg.StateDir
	e.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}
	return os.RemoveAll(filepath.Join(stateDir, "tsnet"))
}

// Close shuts down the tsnet node and all loopback proxies.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.state = StateStopped
	node := e.node
	e.node = nil
	e.nodeReady = false
	httpSrv := e.httpServer
	httpLn := e.httpLn
	e.httpServer = nil
	e.httpLn = nil
	e.httpServing = false
	socksLn := e.socks5Ln
	e.socks5Ln = nil
	e.socks5Serving = false
	e.mu.Unlock()

	if e.httpTransport != nil {
		e.httpTransport.CloseIdleConnections()
	}
	if httpSrv != nil {
		_ = httpSrv.Close()
	}
	if httpLn != nil {
		_ = httpLn.Close()
	}
	if socksLn != nil {
		_ = socksLn.Close()
	}
	if node != nil {
		return node.Close()
	}
	return nil
}

func (e *Engine) ensureNodeReady(ctx context.Context) error {
	for {
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return errors.New("engine is closed")
		}
		if e.node != nil && e.nodeReady {
			e.mu.Unlock()
			return nil
		}
		if e.nodeStarting != nil {
			waitCh := e.nodeStarting
			e.mu.Unlock()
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
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		waitCh := make(chan struct{})
		e.nodeStarting = waitCh
		e.nodeStartErr = nil
		e.state = StateConnecting
		e.lastError = ""
		opts := NodeOptions{
			StateDir:   e.cfg.StateDir,
			Hostname:   e.cfg.Hostname,
			AuthKey:    e.cfg.AuthKey,
			ControlURL: e.cfg.ControlURL,
			Ephemeral:  e.cfg.Ephemeral,
			Logf:       e.cfg.Logf,
		}
		factory := e.cfg.NodeFactory
		e.mu.Unlock()

		node, err := factory(opts)
		if err == nil {
			_, err = node.Start(ctx)
			if err != nil {
				_ = node.Close()
				node = nil
			}
		}

		e.mu.Lock()
		e.nodeStartErr = err
		if err == nil && !e.closed && !e.paused {
			e.node = node
			e.nodeReady = true
			e.state = StateConnected
			e.lastError = ""
		} else {
			if node != nil {
				_ = node.Close()
			}
			e.node = nil
			e.nodeReady = false
			if err != nil {
				e.state = StateError
				e.lastError = err.Error()
			} else {
				e.state = StateStopped
			}
		}
		e.nodeStarting = nil
		close(waitCh)
		e.mu.Unlock()
		return err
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
	}
	e.mu.Lock()
	if e.closed || e.httpLn != nil {
		e.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	e.httpLn = ln
	e.httpServer = srv
	e.httpServing = true
	e.mu.Unlock()

	go func() {
		err := srv.Serve(ln)
		e.mu.Lock()
		if e.httpLn == ln {
			e.httpServing = false
		}
		e.mu.Unlock()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			e.cfg.Logf("http proxy exited: %v", err)
		}
	}()
	return nil
}

func (e *Engine) startSocks5Proxy(preferredAddr string) error {
	ln, err := listenLoopbackPreferring(preferredAddr)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.closed || e.socks5Ln != nil {
		e.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	e.socks5Ln = ln
	e.socks5Serving = true
	e.mu.Unlock()

	go func() {
		e.serveSocks5(ln)
		e.mu.Lock()
		if e.socks5Ln == ln {
			e.socks5Serving = false
		}
		e.mu.Unlock()
	}()
	return nil
}

func (e *Engine) ensureProxiesAlive() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	httpAddr := ""
	if e.httpLn != nil {
		httpAddr = e.httpLn.Addr().String()
	}
	socksAddr := ""
	if e.socks5Ln != nil {
		socksAddr = e.socks5Ln.Addr().String()
	}
	httpAlive := e.httpServing && probeLoopback(httpAddr)
	socksEnabled := *e.cfg.EnableSocks5
	socksAlive := !socksEnabled || (e.socks5Serving && probeLoopback(socksAddr))
	e.mu.Unlock()

	if httpAlive && socksAlive {
		return
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	var oldHTTPServer *http.Server
	var oldHTTPLn net.Listener
	var oldSocksLn net.Listener
	if !httpAlive {
		oldHTTPServer = e.httpServer
		oldHTTPLn = e.httpLn
		e.httpServer = nil
		e.httpLn = nil
		e.httpServing = false
	}
	if socksEnabled && !socksAlive {
		oldSocksLn = e.socks5Ln
		e.socks5Ln = nil
		e.socks5Serving = false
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
	if !httpAlive {
		_ = e.startHTTPProxy(httpAddr)
	}
	if socksEnabled && !socksAlive {
		_ = e.startSocks5Proxy(socksAddr)
	}
}

func listenLoopbackPreferring(preferredAddr string) (net.Listener, error) {
	if preferredAddr != "" {
		if ln, err := net.Listen("tcp", preferredAddr); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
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
