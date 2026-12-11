package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const maxActiveForwards = 32

// ForwardInfo describes an active dedicated loopback TCP port forward into the tailnet.
type ForwardInfo struct {
	ID         string `json:"id"`
	TargetAddr string `json:"targetAddr"`
	LocalAddr  string `json:"localAddr"`
	LocalHost  string `json:"localHost"`
	LocalPort  int    `json:"localPort"`
}

type portForward struct {
	info ForwardInfo
	ln   net.Listener
}

// OpenForward opens a dedicated 127.0.0.1:<ephemeralPort> TCP forwarder targeting
// targetAddr (host:port) over Engine.Dial. This enables HarmonyOS TCPSocket, SSH,
// PostgreSQL/MySQL/Redis, gRPC, and 3rd-party C++/Rust SDKs to reach tailnet
// services with zero proxy handshake changes.
func (e *Engine) OpenForward(targetAddr string) (ForwardInfo, error) {
	target := strings.TrimSpace(targetAddr)
	host, portStr, err := net.SplitHostPort(target)
	if err != nil || strings.TrimSpace(host) == "" {
		return ForwardInfo{}, fmt.Errorf("forward target must be host:port, got %q", targetAddr)
	}
	portNum, pErr := strconv.Atoi(portStr)
	if pErr != nil || portNum < 1 || portNum > 65535 {
		return ForwardInfo{}, fmt.Errorf("invalid forward target port in %q", targetAddr)
	}
	if e.isSelfProxyAddr(target) {
		return ForwardInfo{}, errors.New("refusing to forward to local tsnet proxy")
	}

	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return ForwardInfo{}, ErrEngineClosed
	}
	if e.paused {
		e.mu.Unlock()
		return ForwardInfo{}, ErrEnginePaused
	}
	if len(e.forwards) >= maxActiveForwards {
		e.mu.Unlock()
		return ForwardInfo{}, fmt.Errorf("maximum active port forwards (%d) reached", maxActiveForwards)
	}
	e.mu.Unlock()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return ForwardInfo{}, fmt.Errorf("listen forward loopback: %w", err)
	}
	idHex, err := randomHex(8)
	if err != nil {
		_ = ln.Close()
		return ForwardInfo{}, err
	}
	localAddr := ln.Addr().String()
	localHost, localPortStr, _ := net.SplitHostPort(localAddr)
	localPort, _ := strconv.Atoi(localPortStr)

	pf := &portForward{
		info: ForwardInfo{
			ID:         "fwd-" + idHex,
			TargetAddr: target,
			LocalAddr:  localAddr,
			LocalHost:  localHost,
			LocalPort:  localPort,
		},
		ln: ln,
	}

	e.mu.Lock()
	if e.closed || e.paused {
		e.mu.Unlock()
		_ = ln.Close()
		if e.closed {
			return ForwardInfo{}, ErrEngineClosed
		}
		return ForwardInfo{}, ErrEnginePaused
	}
	e.forwards[pf.info.ID] = pf
	e.mu.Unlock()

	e.safeGo("port-forward-"+pf.info.ID, func() {
		e.serveForward(pf)
	})

	return pf.info, nil
}

// CloseForward closes an active port forward by ID.
func (e *Engine) CloseForward(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("forward id is required")
	}
	e.mu.Lock()
	pf, ok := e.forwards[id]
	if ok {
		delete(e.forwards, id)
	}
	e.mu.Unlock()
	if !ok {
		return nil
	}
	return pf.ln.Close()
}

// ListForwards returns a snapshot of all active port forwards.
func (e *Engine) ListForwards() []ForwardInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.forwardsLocked()
}

func (e *Engine) forwardsLocked() []ForwardInfo {
	if len(e.forwards) == 0 {
		return nil
	}
	out := make([]ForwardInfo, 0, len(e.forwards))
	for _, pf := range e.forwards {
		out = append(out, pf.info)
	}
	return out
}

func (e *Engine) detachForwardsLocked() []*portForward {
	if len(e.forwards) == 0 {
		return nil
	}
	list := make([]*portForward, 0, len(e.forwards))
	for _, pf := range e.forwards {
		list = append(list, pf)
	}
	e.forwards = make(map[string]*portForward)
	return list
}

func (e *Engine) serveForward(pf *portForward) {
	var tempDelay time.Duration
	for {
		clientConn, err := pf.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || e.engineCtx.Err() != nil {
				return
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay *= 2
				if tempDelay > time.Second {
					tempDelay = time.Second
				}
			}
			select {
			case <-time.After(tempDelay):
			case <-e.engineCtx.Done():
				return
			}
			continue
		}
		tempDelay = 0
		if !e.acquireConnSlot() {
			_ = clientConn.Close()
			continue
		}
		e.safeGo("forward-conn-"+pf.info.ID, func() {
			defer e.releaseConnSlot()
			ctx, cancel := context.WithTimeout(e.engineCtx, e.cfg.DialTimeout)
			upstream, dialErr := e.Dial(ctx, "tcp", pf.info.TargetAddr)
			cancel()
			if dialErr != nil {
				e.cfg.Logf("forward %s dial %s failed: %v", pf.info.ID, pf.info.TargetAddr, dialErr)
				_ = clientConn.Close()
				return
			}
			e.relayTracked(clientConn, upstream)
		})
	}
}
