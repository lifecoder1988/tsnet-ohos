package engine

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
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
)

func (e *Engine) serveSocks5(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go e.handleSocks5Conn(conn)
	}
}

func (e *Engine) handleSocks5Conn(conn net.Conn) {
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err := e.socks5Handshake(conn); err != nil {
		_ = conn.Close()
		return
	}

	target, err := readSocks5ConnectTarget(conn)
	if err != nil {
		_, _ = conn.Write([]byte{socks5Version, 0x07, 0x00, socks5AddrIPv4, 0, 0, 0, 0, 0, 0})
		_ = conn.Close()
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.DialTimeout)
	upstream, err := e.Dial(ctx, "tcp", target)
	cancel()
	if err != nil {
		_, _ = conn.Write([]byte{socks5Version, 0x05, 0x00, socks5AddrIPv4, 0, 0, 0, 0, 0, 0})
		_ = conn.Close()
		return
	}

	if _, err := conn.Write([]byte{socks5Version, 0x00, 0x00, socks5AddrIPv4, 0, 0, 0, 0, 0, 0}); err != nil {
		_ = upstream.Close()
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	relayBiDirectional(conn, upstream)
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

	userOK := subtle.ConstantTimeCompare(userBuf, []byte(e.proxyUser)) == 1
	passOK := subtle.ConstantTimeCompare(passBuf, []byte(e.proxyPass)) == 1
	if !userOK || !passOK {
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
	if req[0] != socks5Version || req[1] != socks5CmdConnect {
		return "", errors.New("only SOCKS5 CONNECT is supported")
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
		dom := make([]byte, int(n[0]))
		if _, err := io.ReadFull(conn, dom); err != nil {
			return "", err
		}
		host = string(dom)
	default:
		return "", errors.New("unsupported SOCKS5 address type")
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
		return "", err
	}
	port := binary.BigEndian.Uint16(portBuf[:])
	return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
}
