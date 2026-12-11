package engine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"
)

// RouteMode determines which hosts are dialed through the embedded tsnet node
// versus directly over the host OS network.
type RouteMode string

const (
	// RouteTailnetOnly routes *.ts.net, the active MagicDNS suffix, Tailscale
	// CGNAT (100.64.0.0/10), Tailscale ULA IPv6 (fd7a:115c:a1e0::/48), and any
	// configured RouteCIDRs, RouteSuffixes, or RouteOverrides through tsnet.
	// All other public hosts dial directly.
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
	StatePaused     State = "paused"
	StateError      State = "error"
)

// EventType identifies push events emitted from the engine to native/ArkTS observers.
type EventType string

const (
	EventStateChanged  EventType = "state_changed"
	EventAuthURL       EventType = "auth_url"
	EventPeersUpdated  EventType = "peers_updated"
	EventHealthChanged EventType = "health_changed"
)

const (
	DefaultProxyUsername = "tsnet"
	DefaultDialTimeout   = 15 * time.Second
	DefaultStartTimeout  = 45 * time.Second
	DefaultMaxConns      = 256
	DefaultIdleTimeout   = 5 * time.Minute
)

var (
	tailscaleCGNAT = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleULA6  = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

	ErrEngineClosed = errors.New("engine is closed")
	ErrEnginePaused = errors.New("engine is paused")
)

// DialFunc dials a network address with context cancellation.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// PeerSummary exposes concise real-time peer connectivity & Direct/DERP diagnostics.
type PeerSummary struct {
	ID         string   `json:"id"`
	Hostname   string   `json:"hostname"`
	DNSName    string   `json:"dnsName,omitempty"`
	TailnetIPs []string `json:"tailnetIps,omitempty"`
	Online     bool     `json:"online"`
	Direct     bool     `json:"direct"`
	Relay      string   `json:"relay,omitempty"`
	ExitNode   bool     `json:"exitNode,omitempty"`
}

// Event is pushed asynchronously over the native event callback whenever the
// node state, interactive AuthURL, peer connectivity, or health warnings change.
type Event struct {
	Type        EventType       `json:"type"`
	TimestampMs int64           `json:"timestampMs"`
	Status      *StatusSnapshot `json:"status,omitempty"`
	AuthURL     string          `json:"authUrl,omitempty"`
	Peers       []PeerSummary   `json:"peers,omitempty"`
	Health      []string        `json:"health,omitempty"`
}

// NodeOptions configures an underlying tsnet node.
type NodeOptions struct {
	StateDir               string
	Hostname               string
	AuthKey                string
	ControlURL             string
	Ephemeral              bool
	ExitNode               string
	ExitNodeAllowLANAccess bool
	StateEncryptionKey     []byte
	Logf                   func(format string, args ...any)
	OnUpdate               func(info NodeInfo)
}

// NodeInfo describes live Tailscale identity and diagnostics from Up() / IPN Bus.
type NodeInfo struct {
	TailnetIPs     []string
	MagicDNSSuffix string
	AuthURL        string
	Peers          []PeerSummary
	Health         []string
}

// Node abstracts tailscale.com/tsnet.Server for deterministic testing.
type Node interface {
	Start(ctx context.Context) (NodeInfo, error)
	Dial(ctx context.Context, network, addr string) (net.Conn, error)
	Info() NodeInfo
	NotifyNetworkChange()
	Close() error
}

type routeOverrideRule struct {
	pattern string
	dest    string
}

// Config configures the embedded HarmonyOS tsnet engine.
type Config struct {
	StateDir                 string            `json:"stateDir"`
	Hostname                 string            `json:"hostname"`
	AuthKey                  string            `json:"authKey,omitempty"`
	ControlURL               string            `json:"controlUrl,omitempty"`
	Ephemeral                bool              `json:"ephemeral,omitempty"`
	ExitNode                 string            `json:"exitNode,omitempty"`
	ExitNodeAllowLANAccess   bool              `json:"exitNodeAllowLanAccess,omitempty"`
	StateEncryptionKeyBase64 string            `json:"stateEncryptionKeyBase64,omitempty"`
	RouteMode                RouteMode         `json:"routeMode,omitempty"`
	RouteSuffixes            []string          `json:"routeSuffixes,omitempty"`
	RouteCIDRs               []string          `json:"routeCidrs,omitempty"`
	RouteOverrides           map[string]string `json:"routeOverrides,omitempty"`
	EnableSocks5             *bool             `json:"enableSocks5,omitempty"`
	StartTimeoutMs           int               `json:"startTimeoutMs,omitempty"`
	DialTimeoutMs            int               `json:"dialTimeoutMs,omitempty"`
	MaxConnections           int               `json:"maxConnections,omitempty"`
	CustomRootCAPEM          string            `json:"customRootCaPem,omitempty"`
	AllowInsecureControlURL  bool              `json:"allowInsecureControlUrl,omitempty"`

	StartTimeout        time.Duration                    `json:"-"`
	DialTimeout         time.Duration                    `json:"-"`
	IdleTimeout         time.Duration                    `json:"-"`
	Logf                func(format string, args ...any) `json:"-"`
	EventHandler        func(Event)                      `json:"-"`
	DirectDialer        DialFunc                         `json:"-"`
	NodeFactory         func(NodeOptions) (Node, error)  `json:"-"`
	AllowLoopbackDirect bool                             `json:"-"`

	// Precompiled deterministic routing tables & decoded encryption key built by normalized().
	compiledOverrides  []routeOverrideRule
	compiledCIDRs      []netip.Prefix
	stateEncryptionKey []byte
}

// StatusSnapshot is the JSON-serializable state returned across the C/N-API boundary.
type StatusSnapshot struct {
	State           State         `json:"state"`
	Hostname        string        `json:"hostname,omitempty"`
	TailnetIP       string        `json:"tailnetIp,omitempty"`
	TailnetIPs      []string      `json:"tailnetIps,omitempty"`
	MagicDNSSuffix  string        `json:"magicDnsSuffix,omitempty"`
	AuthURL         string        `json:"authUrl,omitempty"`
	Peers           []PeerSummary `json:"peers,omitempty"`
	Health          []string      `json:"health,omitempty"`
	Forwards        []ForwardInfo `json:"forwards,omitempty"`
	HTTPProxyAddr   string        `json:"httpProxyAddr,omitempty"`
	SOCKS5ProxyAddr string        `json:"socks5ProxyAddr,omitempty"`
	ProxyUsername   string        `json:"proxyUsername,omitempty"`
	ProxyPassword   string        `json:"proxyPassword,omitempty"`
	ProxyRealm      string        `json:"proxyRealm,omitempty"`
	LastError       string        `json:"lastError,omitempty"`
}

func (c Config) normalized() (Config, error) {
	cleanedDir, err := ohoscompat.ValidateStateDir(c.StateDir)
	if err != nil {
		return Config{}, err
	}
	c.StateDir = cleanedDir

	c.Hostname = strings.TrimSpace(c.Hostname)
	if c.Hostname == "" {
		c.Hostname = "ohos-tsnet"
	}
	c.AuthKey = strings.TrimSpace(c.AuthKey)
	c.ExitNode = strings.TrimSpace(c.ExitNode)
	c.ControlURL = strings.TrimSpace(c.ControlURL)
	if c.ControlURL != "" {
		u, parseErr := url.Parse(c.ControlURL)
		if parseErr != nil || u.Host == "" {
			return Config{}, fmt.Errorf("invalid controlUrl %q", c.ControlURL)
		}
		if u.User != nil {
			return Config{}, errors.New("controlUrl must not embed userinfo credentials")
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
		case "http":
			if !c.AllowInsecureControlURL {
				return Config{}, errors.New("controlUrl must use https (set allowInsecureControlUrl=true to override)")
			}
		default:
			return Config{}, fmt.Errorf("unsupported controlUrl scheme %q", u.Scheme)
		}
	}

	if keyB64 := strings.TrimSpace(c.StateEncryptionKeyBase64); keyB64 != "" {
		rawKey, decErr := base64.StdEncoding.DecodeString(keyB64)
		if decErr != nil {
			return Config{}, fmt.Errorf("invalid stateEncryptionKeyBase64: %w", decErr)
		}
		if len(rawKey) != 32 {
			return Config{}, fmt.Errorf("stateEncryptionKeyBase64 must decode to 32 bytes (AES-256), got %d", len(rawKey))
		}
		c.stateEncryptionKey = rawKey
		// Scrub base64 string immediately once decoded.
		c.StateEncryptionKeyBase64 = ""
	}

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

	compiledCIDRs := make([]netip.Prefix, 0, len(c.RouteCIDRs))
	for _, rawCIDR := range c.RouteCIDRs {
		rawCIDR = strings.TrimSpace(rawCIDR)
		if rawCIDR == "" {
			continue
		}
		pfx, parseErr := netip.ParsePrefix(rawCIDR)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid routeCidr %q: %w", rawCIDR, parseErr)
		}
		compiledCIDRs = append(compiledCIDRs, pfx.Masked())
	}
	c.compiledCIDRs = compiledCIDRs

	if len(c.RouteOverrides) > 0 {
		cleanedOverrides := make(map[string]string, len(c.RouteOverrides))
		rules := make([]routeOverrideRule, 0, len(c.RouteOverrides))
		for k, v := range c.RouteOverrides {
			nk := strings.Trim(strings.ToLower(strings.TrimSpace(k)), ".")
			nv := strings.TrimSpace(v)
			if nk == "" || nv == "" {
				continue
			}
			if _, _, splitErr := net.SplitHostPort(nv); splitErr != nil {
				return Config{}, fmt.Errorf("routeOverrides[%q] must be host:port, got %q", k, nv)
			}
			cleanedOverrides[nk] = nv
			rules = append(rules, routeOverrideRule{pattern: nk, dest: nv})
		}
		sort.Slice(rules, func(i, j int) bool {
			if len(rules[i].pattern) != len(rules[j].pattern) {
				return len(rules[i].pattern) > len(rules[j].pattern)
			}
			return rules[i].pattern < rules[j].pattern
		})
		c.RouteOverrides = cleanedOverrides
		c.compiledOverrides = rules
	}

	if c.EnableSocks5 == nil {
		v := true
		c.EnableSocks5 = &v
	}
	if c.StartTimeout <= 0 && c.StartTimeoutMs > 0 {
		c.StartTimeout = time.Duration(c.StartTimeoutMs) * time.Millisecond
	}
	if c.StartTimeout <= 0 {
		c.StartTimeout = DefaultStartTimeout
	}
	if c.DialTimeout <= 0 && c.DialTimeoutMs > 0 {
		c.DialTimeout = time.Duration(c.DialTimeoutMs) * time.Millisecond
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = DefaultDialTimeout
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = DefaultIdleTimeout
	}
	if c.MaxConnections <= 0 {
		c.MaxConnections = DefaultMaxConns
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if c.NodeFactory == nil {
		c.NodeFactory = newTSNetNode
	}
	return c, nil
}

// ResolveRoute decides whether targetAddr (host:port) should be dialed via tsnet
// and optionally rewrites the dial destination using RouteOverrides.
func (c Config) ResolveRoute(targetAddr string) (useTailnet bool, dialAddr string) {
	return c.ResolveRouteWithSuffix(targetAddr, "")
}

// ResolveRouteWithSuffix behaves like ResolveRoute and additionally matches the
// live MagicDNSSuffix (supporting Headscale custom base domains).
func (c Config) ResolveRouteWithSuffix(targetAddr, magicDNSSuffix string) (useTailnet bool, dialAddr string) {
	host, _, err := net.SplitHostPort(targetAddr)
	if err != nil {
		host = targetAddr
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	host = strings.Trim(host, ".")
	if host == "" {
		return false, targetAddr
	}

	for _, rule := range c.compiledOverrides {
		if host == rule.pattern || strings.HasSuffix(host, "."+rule.pattern) {
			return true, rule.dest
		}
	}

	if c.RouteMode == RouteAllTraffic {
		return true, targetAddr
	}

	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		ip = ip.Unmap()
		if tailscaleCGNAT.Contains(ip) || tailscaleULA6.Contains(ip) {
			return true, targetAddr
		}
		for _, pfx := range c.compiledCIDRs {
			if pfx.Contains(ip) {
				return true, targetAddr
			}
		}
		return false, targetAddr
	}

	if host == "ts.net" || strings.HasSuffix(host, ".ts.net") {
		return true, targetAddr
	}
	dynSuffix := strings.Trim(strings.ToLower(strings.TrimSpace(magicDNSSuffix)), ".")
	if dynSuffix != "" && (host == dynSuffix || strings.HasSuffix(host, "."+dynSuffix)) {
		return true, targetAddr
	}
	for _, suffix := range c.RouteSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true, targetAddr
		}
	}
	return false, targetAddr
}
