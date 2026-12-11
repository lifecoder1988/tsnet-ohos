package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

type tsnetNode struct {
	opts NodeOptions

	mu          sync.Mutex
	server      *tsnet.Server
	encStore    *EncryptedFileStore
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
	tsnetDir := filepath.Join(n.opts.StateDir, "tsnet")
	if n.server == nil {
		var store ipn.StateStore
		if len(n.opts.StateEncryptionKey) == 32 {
			enc, err := NewEncryptedFileStore(filepath.Join(tsnetDir, "tailscaled.state"), n.opts.StateEncryptionKey)
			if err != nil {
				n.mu.Unlock()
				return NodeInfo{}, fmt.Errorf("init encrypted state store: %w", err)
			}
			n.encStore = enc
			store = enc
		}
		n.server = &tsnet.Server{
			Dir:        tsnetDir,
			Store:      store,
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

	// Start IPN bus watcher for live AuthURL, peer Direct/DERP status, and health warnings.
	n.startIPNWatcher(s)

	status, err := s.Up(ctx)
	if err != nil {
		if authURL := n.Info().AuthURL; authURL != "" {
			return NodeInfo{AuthURL: authURL}, fmt.Errorf("interactive login required (%s): %w", authURL, err)
		}
		return NodeInfo{}, err
	}

	// Apply Exit Node preferences if requested.
	if n.opts.ExitNode != "" {
		if lc, lcErr := s.LocalClient(); lcErr == nil {
			if prefErr := applyExitNodePrefs(ctx, lc, n.opts.ExitNode, n.opts.ExitNodeAllowLANAccess); prefErr != nil && n.opts.Logf != nil {
				n.opts.Logf("apply exit node %q failed: %v", n.opts.ExitNode, prefErr)
			}
		}
	}

	info := extractNodeInfo(status, "")
	n.mu.Lock()
	if !n.closed {
		n.info = info
	}
	n.mu.Unlock()
	return info, nil
}

func applyExitNodePrefs(ctx context.Context, lc interface {
	EditPrefs(context.Context, *ipn.MaskedPrefs) (*ipn.Prefs, error)
}, exitNode string, allowLAN bool) error {
	mp := &ipn.MaskedPrefs{
		ExitNodeAllowLANAccessSet: true,
		Prefs: ipn.Prefs{
			ExitNodeAllowLANAccess: allowLAN,
		},
	}
	if ip, err := netip.ParseAddr(exitNode); err == nil {
		mp.ExitNodeIPSet = true
		mp.Prefs.ExitNodeIP = ip.Unmap()
	} else {
		mp.ExitNodeIDSet = true
		mp.Prefs.ExitNodeID = tailcfg.StableNodeID(exitNode)
	}
	_, err := lc.EditPrefs(ctx, mp)
	return err
}

func extractNodeInfo(status *ipnstate.Status, authURL string) NodeInfo {
	var info NodeInfo
	info.AuthURL = authURL
	if status == nil {
		return info
	}
	for _, ip := range status.TailscaleIPs {
		info.TailnetIPs = append(info.TailnetIPs, ip.String())
	}
	if status.CurrentTailnet != nil {
		info.MagicDNSSuffix = strings.TrimSuffix(status.CurrentTailnet.MagicDNSSuffix, ".")
	}
	if len(status.Health) > 0 {
		info.Health = append([]string(nil), status.Health...)
	}
	if len(status.Peer) > 0 {
		peers := make([]PeerSummary, 0, len(status.Peer))
		for _, ps := range status.Peer {
			if ps == nil {
				continue
			}
			pIPs := make([]string, 0, len(ps.TailscaleIPs))
			for _, ip := range ps.TailscaleIPs {
				pIPs = append(pIPs, ip.String())
			}
			peers = append(peers, PeerSummary{
				ID:         string(ps.ID),
				Hostname:   ps.HostName,
				DNSName:    strings.TrimSuffix(ps.DNSName, "."),
				TailnetIPs: pIPs,
				Online:     ps.Online,
				Direct:     strings.TrimSpace(ps.CurAddr) != "",
				Relay:      ps.Relay,
				ExitNode:   ps.ExitNode,
			})
		}
		sort.Slice(peers, func(i, j int) bool {
			if peers[i].Online != peers[j].Online {
				return peers[i].Online
			}
			return peers[i].Hostname < peers[j].Hostname
		})
		info.Peers = peers
	}
	return info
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

		opts := ipn.NotifyInitialState | ipn.NotifyInitialHealthState | ipn.NotifyPeerChanges
		watcher, wErr := lc.WatchIPNBus(watchCtx, opts)
		if wErr != nil {
			return
		}
		defer watcher.Close()

		for {
			notify, nextErr := watcher.Next()
			if nextErr != nil {
				return
			}

			authURLChanged := false
			refreshStatus := notify.SelfChange != nil ||
				len(notify.PeersChanged) > 0 ||
				len(notify.PeersRemoved) > 0 ||
				notify.Health != nil ||
				(notify.State != nil && *notify.State == ipn.Running)

			n.mu.Lock()
			if n.closed {
				n.mu.Unlock()
				return
			}
			if notify.BrowseToURL != nil && *notify.BrowseToURL != "" && n.info.AuthURL != *notify.BrowseToURL {
				n.info.AuthURL = *notify.BrowseToURL
				authURLChanged = true
			}
			if notify.State != nil && *notify.State == ipn.Running && n.info.AuthURL != "" {
				n.info.AuthURL = ""
				authURLChanged = true
			}
			snapForAuth := n.cloneInfoLocked()
			n.mu.Unlock()

			if authURLChanged && n.opts.OnUpdate != nil {
				n.opts.OnUpdate(snapForAuth)
			}

			if refreshStatus {
				if st, stErr := lc.Status(watchCtx); stErr == nil && st != nil {
					n.mu.Lock()
					if !n.closed {
						curAuth := n.info.AuthURL
						n.info = extractNodeInfo(st, curAuth)
						updated := n.cloneInfoLocked()
						n.mu.Unlock()
						if n.opts.OnUpdate != nil {
							n.opts.OnUpdate(updated)
						}
					} else {
						n.mu.Unlock()
					}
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

func (n *tsnetNode) cloneInfoLocked() NodeInfo {
	out := n.info
	if len(n.info.TailnetIPs) > 0 {
		out.TailnetIPs = append([]string(nil), n.info.TailnetIPs...)
	}
	if len(n.info.Health) > 0 {
		out.Health = append([]string(nil), n.info.Health...)
	}
	if len(n.info.Peers) > 0 {
		out.Peers = make([]PeerSummary, len(n.info.Peers))
		for i, p := range n.info.Peers {
			cp := p
			if len(p.TailnetIPs) > 0 {
				cp.TailnetIPs = append([]string(nil), p.TailnetIPs...)
			}
			out.Peers[i] = cp
		}
	}
	return out
}

func (n *tsnetNode) Info() NodeInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cloneInfoLocked()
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
	enc := n.encStore
	n.server = nil
	n.encStore = nil
	n.info = NodeInfo{}
	n.mu.Unlock()

	if watchCancel != nil {
		watchCancel()
	}
	if watchDone != nil {
		<-watchDone
	}
	if startDone != nil {
		<-startDone
	}
	var err error
	if s != nil {
		err = s.Close()
	}
	if enc != nil {
		enc.ZeroKey()
	}
	return err
}
