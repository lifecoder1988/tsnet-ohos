package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// RouteMode determines which hosts are dialed through the embedded tsnet node
// versus directly over the host OS network.
type RouteMode string

const (
	// RouteTailnetOnly routes *.ts.net, Tailscale CGNAT (100.64.0.0/10),
	// Tailscale ULA IPv6 (fd7a:115c:a1e0::/48), and any configured RouteSuffixes
	// or RouteOverrides through tsnet. All other public hosts dial directly.
	RouteTailnetOnly RouteMode = "tailnet_only"

	// RouteAllTraffic routes every host accepted by the local proxies through tsnet.
	RouteAllTraffic RouteMode = "all_traffic"
)

// State describes the lifecycle state of the embedded tsnet node.
type State string

const (
	StateStopped    State = "stopped"
	StateConnecting State = "connecting"
	StateConnected  State = "connected"
	StateError      State = "error"
)

const (
	DefaultProxyUsername = "tsnet"
	DefaultDialTimeout   = 15 * time.Second
	DefaultStartTimeout  = 45 * time.Second
)

var (
	tailscaleCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleULA6  = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// DialFunc dials a network address with context cancellation.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// NodeOptions configures an underlying tsnet node.
type NodeOptions struct {
	StateDir   string
	Hostname   string
	AuthKey    string
	ControlURL string
	Ephemeral  bool
	Logf       func(format string, args ...any)
}

// NodeInfo describes live Tailscale identity information after Up().
type NodeInfo struct {
	TailnetIPs     []string
	MagicDNSSuffix string
}

// Node abstracts tailscale.com/tsnet.Server for deterministic testing.
type Node interface {
	Start(ctx context.Context) (NodeInfo, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
	Info() NodeInfo
	Close() error
}

// Config configures the embedded HarmonyOS tsnet engine.
type Config struct {
	StateDir       string            `json:"stateDir"`
	Hostname       string            `json:"hostname"`
	AuthKey        string            `json:"authKey,omitempty"`
	ControlURL     string            `json:"controlUrl,omitempty"`
	Ephemeral      bool              `json:"ephemeral,omitempty"`
	RouteMode      RouteMode         `json:"routeMode,omitempty"`
	RouteSuffixes  []string          `json:"routeSuffixes,omitempty"`
	RouteOverrides map[string]string `json:"routeOverrides,omitempty"`
	EnableSocks5   *bool             `json:"enableSocks5,omitempty"`

	StartTimeout time.Duration `json:"-"`
	DialTimeout  time.Duration `json:"-"`
	Logf         func(format string, args ...any) `json:"-"`
	DirectDialer DialFunc                         `json:"-"`
	NodeFactory  func(NodeOptions) (Node, error)  `json:"-"`
}

// StatusSnapshot is the JSON-serializable state returned across the C/N-API boundary.
type StatusSnapshot struct {
	State           State    `json:"state"`
	Hostname        string   `json:"hostname,omitempty"`
	TailnetIP       string   `json:"tailnetIp,omitempty"`
	TailnetIPs      []string `json:"tailnetIps,omitempty"`
	MagicDNSSuffix  string   `json:"magicDnsSuffix,omitempty"`
	HTTPProxyAddr   string   `json:"httpProxyAddr,omitempty"`
	SOCKS5ProxyAddr string   `json:"socks5ProxyAddr,omitempty"`
	ProxyUsername   string   `json:"proxyUsername,omitempty"`
	ProxyPassword   string   `json:"proxyPassword,omitempty"`
	LastError       string   `json:"lastError,omitempty"`
}

func (c Config) normalized() (Config, error) {
	c.StateDir = strings.TrimSpace(c.StateDir)
	if c.StateDir == "" {
		return Config{}, errors.New("stateDir is required")
	}
	c.Hostname = strings.TrimSpace(c.Hostname)
	if c.Hostname == "" {
		c.Hostname = "ohos-tsnet"
	}
	c.AuthKey = strings.TrimSpace(c.AuthKey)
	c.ControlURL = strings.TrimSpace(c.ControlURL)

	switch c.RouteMode {
	case "", RouteTailnetOnly:
		c.RouteMode = RouteTailnetOnly
	case RouteAllTraffic:
		c.RouteMode = RouteAllTraffic
	default:
		return Config{}, fmt.Errorf("unsupported routeMode %q", c.RouteMode)
	}

	cleanedSuffixes := make([]string, 0, len(c.RouteSuffixes))
	for _, s := range c.RouteSuffixes {
		s = strings.Trim(strings.ToLower(strings.TrimSpace(s)), ".")
		if s != "" {
			cleanedSuffixes = append(cleanedSuffixes, s)
		}
	}
	c.RouteSuffixes = cleanedSuffixes

	if len(c.RouteOverrides) > 0 {
		cleanedOverrides := make(map[string]string, len(c.RouteOverrides))
		for k, v := range c.RouteOverrides {
			nk := strings.Trim(strings.ToLower(strings.TrimSpace(k)), ".")
			nv := strings.TrimSpace(v)
			if nk != "" && nv != "" {
				cleanedOverrides[nk] = nv
			}
		}
		c.RouteOverrides = cleanedOverrides
	}

	if c.EnableSocks5 == nil {
		v := true
		c.EnableSocks5 = &v
	}
	if c.StartTimeout <= 0 {
		c.StartTimeout = DefaultStartTimeout
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = DefaultDialTimeout
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.DirectDialer == nil {
		d := &net.Dialer{Timeout: c.DialTimeout, KeepAlive: 30 * time.Second}
		c.DirectDialer = d.DialContext
	}
	if c.NodeFactory == nil {
		c.NodeFactory = newTSNetNode
	}
	return c, nil
}

// ResolveRoute decides whether targetAddr (host:port) should be dialed via tsnet
// and optionally rewrites the dial destination using RouteOverrides.
func (c Config) ResolveRoute(targetAddr string) (useTailnet bool, dialAddr string) {
	host, _, err := net.SplitHostPort(targetAddr)
	if err != nil {
		host = targetAddr
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false, targetAddr
	}

	// Exact or suffix override (e.g. "app.internal" -> "100.64.0.10:443").
	for pattern, dest := range c.RouteOverrides {
		if host == pattern || strings.HasSuffix(host, "."+pattern) {
			return true, dest
		}
	}

	if c.RouteMode == RouteAllTraffic {
		return true, targetAddr
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if tailscaleCGNAT.Contains(ip) || tailscaleULA6.Contains(ip) {
			return true, targetAddr
		}
		return false, targetAddr
	}

	if host == "ts.net" || strings.HasSuffix(host, ".ts.net") {
		return true, targetAddr
	}
	for _, suffix := range c.RouteSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true, targetAddr
		}
	}
	return false, targetAddr
}
