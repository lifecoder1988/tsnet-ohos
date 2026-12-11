package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"

	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

type tsnetNode struct {
	opts NodeOptions

	mu          sync.Mutex
	server      *tsnet.Server
	info        NodeInfo
	starting    bool
	startDone   chan struct{}
	watchCancel context.CancelFunc
	watchDone   chan struct{}
	closed      bool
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
			UserLogf:   n.opts.Logf,
		}
	}
	s := n.server
	startDone := make(chan struct{})
	n.starting = true
	n.startDone = startDone
	n.mu.Unlock()

	defer func() {
		n.mu.Lock()
		n.starting = false
		if n.startDone == startDone {
			close(startDone)
			n.startDone = nil
		}
		n.mu.Unlock()
	}()

	if err := s.Start(); err != nil {
		return NodeInfo{}, err
	}

	// Start a lightweight IPN bus watcher to capture interactive AuthURL
	// immediately and keep TailnetIPs/MagicDNSSuffix fresh after startup.
	n.startIPNWatcher(s)

	status, err := s.Up(ctx)
	if err != nil {
		if authURL := n.Info().AuthURL; authURL != "" {
			return NodeInfo{AuthURL: authURL}, fmt.Errorf("interactive login required (%s): %w", authURL, err)
		}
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
	if !n.closed {
		n.info = info
	}
	n.mu.Unlock()
	return info, nil
}

func (n *tsnetNode) startIPNWatcher(s *tsnet.Server) {
	lc, err := s.LocalClient()
	if err != nil {
		return
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		cancel()
		return
	}
	if n.watchCancel != nil {
		n.watchCancel()
	}
	n.watchCancel = cancel
	n.watchDone = done
	n.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil && n.opts.Logf != nil {
				n.opts.Logf("ipn watcher panic recovered: %v", r)
			}
		}()

		watcher, wErr := lc.WatchIPNBus(watchCtx, ipn.NotifyInitialState)
		if wErr != nil {
			return
		}
		defer watcher.Close()

		for {
			notify, nextErr := watcher.Next()
			if nextErr != nil {
				return
			}
			refreshStatus := notify.SelfChange != nil || (notify.State != nil && *notify.State == ipn.Running)
			n.mu.Lock()
			if n.closed {
				n.mu.Unlock()
				return
			}
			if notify.BrowseToURL != nil && *notify.BrowseToURL != "" {
				n.info.AuthURL = *notify.BrowseToURL
			}
			if notify.State != nil && *notify.State == ipn.Running {
				n.info.AuthURL = ""
			}
			n.mu.Unlock()

			if refreshStatus {
				if st, stErr := lc.StatusWithoutPeers(watchCtx); stErr == nil && st != nil {
					var ips []string
					for _, ip := range st.TailscaleIPs {
						ips = append(ips, ip.String())
					}
					var suffix string
					if st.CurrentTailnet != nil {
						suffix = strings.TrimSuffix(st.CurrentTailnet.MagicDNSSuffix, ".")
					}
					n.mu.Lock()
					if !n.closed {
						if len(ips) > 0 {
							n.info.TailnetIPs = ips
						}
						if suffix != "" {
							n.info.MagicDNSSuffix = suffix
						}
					}
					n.mu.Unlock()
				}
			}
		}
	}()
}

// NotifyNetworkChange injects a link-change event directly into Tailscale's
// netmon.Monitor so GOOS=android polling (10-minute default) immediately
// re-probes interfaces and rebinds MagicSock on Wi-Fi <-> 5G transitions.
func (n *tsnetNode) NotifyNetworkChange() {
	n.mu.Lock()
	s := n.server
	closed := n.closed
	n.mu.Unlock()
	if closed || s == nil {
		return
	}
	if sys := s.Sys(); sys != nil {
		if mon, ok := sys.NetMon.GetOK(); ok && mon != nil {
			mon.InjectEvent()
		}
	}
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
	watchCancel := n.watchCancel
	watchDone := n.watchDone
	n.watchCancel = nil
	n.watchDone = nil
	startDone := n.startDone
	s := n.server
	n.server = nil
	n.info = NodeInfo{}
	n.mu.Unlock()

	if watchCancel != nil {
		watchCancel()
	}
	if watchDone != nil {
		<-watchDone
	}
	// Honor tsnet.Server contract: Close must not run concurrently with Start.
	if startDone != nil {
		<-startDone
	}
	if s != nil {
		return s.Close()
	}
	return nil
}
