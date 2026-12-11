package engine

import (
	"bufio"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"time"
)

var relayBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32*1024)
		return &b
	},
}

// Hop-by-hop headers per RFC 9110 §7.6.1.
var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func (e *Engine) connectHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, realm := e.proxyCreds()
		authHeader := r.Header.Get("Proxy-Authorization")
		if !verifyBasicAuth(authHeader, user, pass) {
			// Apply a brief delay only when credentials were supplied and wrong (not on initial 407 challenge).
			if authHeader != "" {
				e.authFailPenalty()
			}
			w.Header().Set("Proxy-Authenticate", fmt.Sprintf(`Basic realm="%s"`, realm))
			w.Header().Set("Connection", "close")
			http.Error(w, "proxy authentication required", http.StatusProxyAuthRequired)
			return
		}
		if r.Method == http.MethodConnect {
			e.handleConnect(w, r)
			return
		}
		e.handlePlainHTTPProxy(w, r)
	})
}

func verifyBasicAuth(header, expectedUser, expectedPass string) bool {
	const prefix = "Basic "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header[len(prefix):]))
	if err != nil {
		return false
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return false
	}
	userMatch := subtle.ConstantTimeCompare([]byte(user), []byte(expectedUser)) == 1
	passMatch := subtle.ConstantTimeCompare([]byte(pass), []byte(expectedPass)) == 1
	return userMatch && passMatch
}

func (e *Engine) handleConnect(w http.ResponseWriter, r *http.Request) {
	if !e.acquireConnSlot() {
		http.Error(w, "proxy connection limit reached", http.StatusServiceUnavailable)
		return
	}
	defer e.releaseConnSlot()

	target := strings.TrimSpace(r.Host)
	if target == "" && r.URL != nil {
		target = strings.TrimSpace(r.URL.Host)
	}
	if target == "" {
		http.Error(w, "missing CONNECT target", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(strings.Trim(target, "[]"), "443")
	}

	upstream, err := e.Dial(r.Context(), "tcp", target)
	if err != nil {
		e.cfg.Logf("connect dial failed for %s: %v", target, err)
		http.Error(w, "upstream connection failed", http.StatusBadGateway)
		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, bufRW, err := hijacker.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}

	proto := fmt.Sprintf("HTTP/%d.%d", r.ProtoMajor, r.ProtoMinor)
	if r.ProtoMajor == 0 {
		proto = "HTTP/1.1"
	}
	if _, err := io.WriteString(clientConn, proto+" 200 Connection Established\r\n\r\n"); err != nil {
		_ = clientConn.Close()
		_ = upstream.Close()
		return
	}

	var wrappedClient net.Conn = clientConn
	if bufRW != nil && bufRW.Reader.Buffered() > 0 {
		wrappedClient = &bufferedConn{Conn: clientConn, reader: bufRW.Reader}
	}

	e.relayTracked(wrappedClient, upstream)
}

func (e *Engine) handlePlainHTTPProxy(w http.ResponseWriter, r *http.Request) {
	if r.URL == nil || r.URL.Host == "" {
		http.Error(w, "plain proxy requires absolute URL", http.StatusBadRequest)
		return
	}
	scheme := strings.ToLower(r.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		http.Error(w, "unsupported proxy URL scheme", http.StatusBadRequest)
		return
	}

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	stripHopByHopHeaders(outReq.Header)

	resp, err := e.httpTransport.RoundTrip(outReq)
	if err != nil {
		e.cfg.Logf("plain http proxy failed for %s: %v", r.URL.Host, err)
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	stripHopByHopHeaders(resp.Header)
	copyHeaders(w.Header(), resp.Header)

	// Announce trailers if present.
	if len(resp.Trailer) > 0 {
		trailerKeys := make([]string, 0, len(resp.Trailer))
		for k := range resp.Trailer {
			trailerKeys = append(trailerKeys, k)
		}
		w.Header().Set("Trailer", strings.Join(trailerKeys, ", "))
	}

	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		copyWithFlush(w, resp.Body, flusher)
	} else {
		bufPtr := relayBufPool.Get().(*[]byte)
		_, _ = io.CopyBuffer(w, resp.Body, *bufPtr)
		relayBufPool.Put(bufPtr)
	}

	if len(resp.Trailer) > 0 {
		copyHeaders(w.Header(), resp.Trailer)
	}
}

func stripHopByHopHeaders(h http.Header) {
	if h == nil {
		return
	}
	for _, connVal := range h.Values("Connection") {
		for _, field := range strings.Split(connVal, ",") {
			if trimmed := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(field)); trimmed != "" {
				h.Del(trimmed)
			}
		}
	}
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func copyWithFlush(w io.Writer, r io.Reader, flusher http.Flusher) {
	bufPtr := relayBufPool.Get().(*[]byte)
	defer relayBufPool.Put(bufPtr)
	buf := *bufPtr
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, wErr := w.Write(buf[:n]); wErr != nil {
				return
			}
			flusher.Flush()
		}
		if err != nil {
			return
		}
	}
}

func (e *Engine) relayTracked(a, b net.Conn) {
	idle := e.cfg.IdleTimeout
	ca := newIdleConn(a, idle)
	cb := newIdleConn(b, idle)
	e.trackConn(ca)
	e.trackConn(cb)
	defer func() {
		e.untrackConn(ca)
		e.untrackConn(cb)
		_ = ca.Close()
		_ = cb.Close()
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				e.cfg.Logf("recovered panic in relay pipe: %v", r)
				_ = dst.Close()
				_ = src.Close()
			}
		}()

		bufPtr := relayBufPool.Get().(*[]byte)
		_, err := io.CopyBuffer(dst, src, *bufPtr)
		relayBufPool.Put(bufPtr)

		if err != nil {
			_ = dst.Close()
			_ = src.Close()
			return
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
			// Prevent a half-closed peer from pinning the reverse copy forever.
			_ = dst.SetReadDeadline(time.Now().Add(10 * time.Second))
		} else {
			_ = dst.Close()
		}
	}
	go pipe(ca, cb)
	go pipe(cb, ca)
	wg.Wait()
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) {
	if b.reader != nil && b.reader.Buffered() > 0 {
		return b.reader.Read(p)
	}
	return b.Conn.Read(p)
}

func (b *bufferedConn) CloseWrite() error {
	if cw, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

type idleConn struct {
	net.Conn
	timeout time.Duration
}

func newIdleConn(c net.Conn, timeout time.Duration) *idleConn {
	return &idleConn{Conn: c, timeout: timeout}
}

func (ic *idleConn) Read(p []byte) (int, error) {
	if ic.timeout > 0 {
		_ = ic.Conn.SetReadDeadline(time.Now().Add(ic.timeout))
	}
	return ic.Conn.Read(p)
}

func (ic *idleConn) Write(p []byte) (int, error) {
	if ic.timeout > 0 {
		_ = ic.Conn.SetWriteDeadline(time.Now().Add(ic.timeout))
	}
	return ic.Conn.Write(p)
}

func (ic *idleConn) CloseWrite() error {
	if cw, ok := ic.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}
