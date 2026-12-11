package engine

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"

	"tailscale.com/tsnet"
)

type tsnetNode struct {
	opts NodeOptions

	mu     sync.Mutex
	server *tsnet.Server
	info   NodeInfo
	closed bool
}

func newTSNetNode(opts NodeOptions) (Node, error) {
	if opts.StateDir == "" {
		return nil, errors.New("tsnet stateDir is required")
	}
	if opts.Hostname == "" {
		return nil, errors.New("tsnet hostname is required")
	}
	return &tsnetNode{opts: opts}, nil
}

func (n *tsnetNode) Start(ctx context.Context) (NodeInfo, error) {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return NodeInfo{}, errors.New("tsnet node is closed")
	}
	if n.server == nil {
		n.server = &tsnet.Server{
			Dir:        filepath.Join(n.opts.StateDir, "tsnet"),
			Hostname:   n.opts.Hostname,
			AuthKey:    n.opts.AuthKey,
			ControlURL: n.opts.ControlURL,
			Ephemeral:  n.opts.Ephemeral,
			Logf:       n.opts.Logf,
		}
	}
	s := n.server
	n.mu.Unlock()

	status, err := s.Up(ctx)
	if err != nil {
		return NodeInfo{}, err
	}

	var info NodeInfo
	if status != nil {
		for _, ip := range status.TailscaleIPs {
			info.TailnetIPs = append(info.TailnetIPs, ip.String())
		}
		if status.CurrentTailnet != nil {
			info.MagicDNSSuffix = strings.TrimSuffix(status.CurrentTailnet.MagicDNSSuffix, ".")
		}
	}

	n.mu.Lock()
	n.info = info
	n.mu.Unlock()
	return info, nil
}

func (n *tsnetNode) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.mu.Lock()
	s := n.server
	n.mu.Unlock()
	if s == nil {
		return nil, errors.New("tsnet node not started")
	}
	return s.Dial(ctx, network, addr)
}

func (n *tsnetNode) Info() NodeInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.info
	if len(n.info.TailnetIPs) > 0 {
		out.TailnetIPs = append([]string(nil), n.info.TailnetIPs...)
	}
	return out
}

func (n *tsnetNode) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	s := n.server
	n.server = nil
	n.info = NodeInfo{}
	n.mu.Unlock()
	if s != nil {
		return s.Close()
	}
	return nil
}
