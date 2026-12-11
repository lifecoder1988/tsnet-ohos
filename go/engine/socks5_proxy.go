package engine

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"syscall"
	"time"
)

const (
	socks5Version         = 0x05
	socks5AuthUserPass    = 0x02
	socks5AuthNoAccept    = 0xFF
	socks5UserPassVersion = 0x01
	socks5CmdConnect      = 0x01
	socks5AddrIPv4        = 0x01
	socks5AddrDomain      = 0x03
	socks5AddrIPv6        = 0x04

	socks5RepSucceeded            = 0x00
	socks5RepGeneralFailure       = 0x01
	socks5RepNetworkUnreachable   = 0x03
	socks5RepHostUnreachable      = 0x04
	socks5RepConnectionRefused    = 0x05
	socks5RepCommandNotSupported  = 0x07
	socks5RepAddrTypeNotSupported = 0x08
)

var (
	errSocks5CmdUnsupported  = errors.New("only SOCKS5 CONNECT is supported")
	errSocks5AddrUnsupported = errors.New("unsupported SOCKS5 address type")
)

func (e *Engine) serveSocks5(ln net.Listener) {
	var tempDelay time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || e.engineCtx.Err() != nil {
				return
			}
			// Exponential backoff avoids 100% CPU busy-spin on persistent accept errors (e.g. EMFILE).
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay *= 2
				if tempDelay > time.Second {
					tempDelay = time.Second
				}
			}
			e.cfg.Logf("socks5 accept error (retrying in %v): %v", tempDelay, err)
			select {
			case <-time.After(tempDelay):
			case <-e.engineCtx.Done():
				return
			}
			continue
		}
		tempDelay = 0
		if !e.acquireConnSlot() {
			_ = conn.Close()
			continue
		}
		e.safeGo("socks5-conn", func() {
			defer e.releaseConnSlot()
			e.handleSocks5Conn(conn)
		})
	}
}

func (e *Engine) handleSocks5Conn(conn net.Conn) {
	e.trackConn(conn)
	closed := false
	defer func() {
		if !closed {
			e.untrackConn(conn)
			_ = conn.Close()
		}
	}()

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := e.socks5Handshake(conn); err != nil {
		return
	}

	target, err := readSocks5ConnectTarget(conn)
	if err != nil {
		rep := byte(socks5RepGeneralFailure)
		if errors.Is(err, errSocks5CmdUnsupported) {
			rep = socks5RepCommandNotSupported
		} else if errors.Is(err, errSocks5AddrUnsupported) {
			rep = socks5RepAddrTypeNotSupported
		}
		writeSocks5Reply(conn, rep, nil)
		return
	}

	ctx, cancel := context.WithTimeout(e.engineCtx, e.cfg.DialTimeout)
	upstream, err := e.Dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		writeSocks5Reply(conn, mapDialErrorToSocks5Rep(err), nil)
		return
	}

	if err := writeSocks5Reply(conn, socks5RepSucceeded, upstream.LocalAddr()); err != nil {
		_ = upstream.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})

	// Hand off tracking to relayTracked to avoid double-tracking.
	e.untrackConn(conn)
	closed = true
	e.relayTracked(conn, upstream)
}

func (e *Engine) socks5Handshake(conn net.Conn) error {
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != socks5Version {
		return errors.New("unsupported socks version")
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	hasUserPass := false
	for _, m := range methods {
		if m == socks5AuthUserPass {
			hasUserPass = true
			break
		}
	}
	if !hasUserPass {
		_, _ = conn.Write([]byte{socks5Version, socks5AuthNoAccept})
		return errors.New("client does not offer username/password auth")
	}
	if _, err := conn.Write([]byte{socks5Version, socks5AuthUserPass}); err != nil {
		return err
	}

	// RFC 1929 username/password subnegotiation.
	var authHdr [2]byte
	if _, err := io.ReadFull(conn, authHdr[:]); err != nil {
		return err
	}
	if authHdr[0] != socks5UserPassVersion {
		_, _ = conn.Write([]byte{socks5UserPassVersion, 0x01})
		return errors.New("invalid socks5 auth version")
	}
	userBuf := make([]byte, int(authHdr[1]))
	if _, err := io.ReadFull(conn, userBuf); err != nil {
		return err
	}
	var passLen [1]byte
	if _, err := io.ReadFull(conn, passLen[:]); err != nil {
		return err
	}
	passBuf := make([]byte, int(passLen[0]))
	if _, err := io.ReadFull(conn, passBuf); err != nil {
		return err
	}

	expectedUser, expectedPass, _ := e.proxyCreds()
	userOK := subtle.ConstantTimeCompare(userBuf, []byte(expectedUser)) == 1
	passOK := subtle.ConstantTimeCompare(passBuf, []byte(expectedPass)) == 1
	if !userOK || !passOK {
		e.authFailPenalty()
		_, _ = conn.Write([]byte{socks5UserPassVersion, 0x01})
		return errors.New("socks5 authentication failed")
	}
	_, err := conn.Write([]byte{socks5UserPassVersion, 0x00})
	return err
}

func readSocks5ConnectTarget(conn net.Conn) (string, error) {
	var req [4]byte
	if _, err := io.ReadFull(conn, req[:]); err != nil {
		return "", err
	}
	if req[0] != socks5Version {
		return "", errors.New("unsupported socks version")
	}
	if req[1] != socks5CmdConnect {
		return "", errSocks5CmdUnsupported
	}
	if req[2] != 0x00 {
		return "", errors.New("invalid SOCKS5 reserved byte")
	}

	var host string
	switch req[3] {
	case socks5AddrIPv4:
		var ip [4]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case socks5AddrIPv6:
		var ip [16]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case socks5AddrDomain:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return "", err
		}
		if n[0] == 0 {
			return "", errors.New("empty SOCKS5 domain")
		}
		dom := make([]byte, int(n[0]))
		if _, err := io.ReadFull(conn, dom); err != nil {
			return "", err
		}
		host = string(dom)
	default:
		return "", errSocks5AddrUnsupported
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
		return "", err
	}
	port := binary.BigEndian.Uint16(portBuf[:])
	if port == 0 {
		return "", errors.New("invalid SOCKS5 port 0")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
}

func writeSocks5Reply(conn net.Conn, rep byte, bindAddr net.Addr) error {
	if bindAddr != nil {
		if ap, err := netip.ParseAddrPort(bindAddr.String()); err == nil {
			ip := ap.Addr().Unmap()
			var port [2]byte
			binary.BigEndian.PutUint16(port[:], ap.Port())
			if ip.Is4() {
				b := make([]byte, 0, 10)
				b = append(b, socks5Version, rep, 0x00, socks5AddrIPv4)
				b = append(b, ip.AsSlice()...)
				b = append(b, port[:]...)
				_, err = conn.Write(b)
				return err
			}
			if ip.Is6() {
				b := make([]byte, 0, 22)
				b = append(b, socks5Version, rep, 0x00, socks5AddrIPv6)
				b = append(b, ip.AsSlice()...)
				b = append(b, port[:]...)
				_, err = conn.Write(b)
				return err
			}
		}
	}
	_, err := conn.Write([]byte{socks5Version, rep, 0x00, socks5AddrIPv4, 0, 0, 0, 0, 0, 0})
	return err
}

func mapDialErrorToSocks5Rep(err error) byte {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return socks5RepConnectionRefused
	}
	if errors.Is(err, syscall.ENETUNREACH) {
		return socks5RepNetworkUnreachable
	}
	if errors.Is(err, syscall.EHOSTUNREACH) {
		return socks5RepHostUnreachable
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return socks5RepHostUnreachable
	}
	return socks5RepGeneralFailure
}
