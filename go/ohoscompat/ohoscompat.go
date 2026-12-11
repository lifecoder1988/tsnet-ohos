// Package ohoscompat provides runtime compatibility shims that allow
// tailscale.com/tsnet and Go's standard net/crypto packages to run inside
// HarmonyOS NEXT (OpenHarmony) application sandboxes without modifying the
// Go compiler or requiring system VPN privileges.
package ohoscompat

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tailscale.com/net/netmon"
)

// DefaultSystemCertFile is the HarmonyOS NEXT system CA bundle path.
// HarmonyOS SELinux denies opendir("/etc/ssl/certs") to app UIDs, while
// direct open() of /etc/ssl/certs/cacert.pem is permitted.
const DefaultSystemCertFile = "/etc/ssl/certs/cacert.pem"

var (
	initOnce          sync.Once
	fallbackRootsOnce sync.Once
	fallbackRootsOK   bool

	sandboxEnvMu sync.Mutex

	hooksMu            sync.RWMutex
	systemInterfacesFn = net.Interfaces
	outboundProbeFn    = defaultProbeOutboundIP
	extraProbeTargets  []string

	dnsMu          sync.RWMutex
	dnsServers     []string
	dnsInstallOnce sync.Once
)

// Init installs all HarmonyOS runtime compatibility hooks (system CA roots and
// netmon interface fallback). It is safe to call multiple times.
func Init() {
	initOnce.Do(func() {
		LoadSystemCerts(DefaultSystemCertFile)
		RegisterNetmonFallback()
	})
}

// LoadSystemCerts points Go's crypto/x509 at certFile via SSL_CERT_FILE (if unset)
// and registers the parsed PEM bundle via x509.SetFallbackRoots at most once per
// process (avoiding the stdlib panic on repeated SetFallbackRoots calls).
// Returns true if at least one certificate was loaded.
func LoadSystemCerts(certFile string) bool {
	certFile = strings.TrimSpace(certFile)
	if certFile == "" {
		return false
	}
	data, err := os.ReadFile(certFile)
	if err != nil || len(data) == 0 {
		return false
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return false
	}

	sandboxEnvMu.Lock()
	if os.Getenv("SSL_CERT_FILE") == "" {
		_ = os.Setenv("SSL_CERT_FILE", certFile)
	}
	sandboxEnvMu.Unlock()

	fallbackRootsOnce.Do(func() {
		x509.SetFallbackRoots(pool)
		fallbackRootsOK = true
	})
	return true
}

// RegisterNetmonFallback registers a tailscale.com/net/netmon interface getter
// that uses net.Interfaces() when permitted and falls back to kernel UDP route
// table source-IP discovery when HarmonyOS SELinux blocks NETLINK_ROUTE
// ("route ip+net: netlinkrib: permission denied").
func RegisterNetmonFallback() {
	netmon.RegisterInterfaceGetter(ohosInterfaces)
}

// SetOutboundProbeTargets configures optional host:port probe destinations
// (for example, a private intranet Headscale server IP) consulted after public
// defaults when NETLINK_ROUTE is unavailable.
func SetOutboundProbeTargets(targets ...string) {
	cleaned := make([]string, 0, len(targets))
	for _, t := range targets {
		t = strings.TrimSpace(t)
		if t != "" {
			cleaned = append(cleaned, t)
		}
	}
	hooksMu.Lock()
	extraProbeTargets = cleaned
	hooksMu.Unlock()
}

// SetDNSServers configures active OS DNS servers (for example from HarmonyOS
// connection.getConnectionProperties().dnses) for Go's pure-Go resolver when
// /etc/resolv.conf is absent or stale. Passing an empty slice restores default
// resolver dialing.
func SetDNSServers(servers []string) {
	cleaned := make([]string, 0, len(servers))
	for _, raw := range servers {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(s); err != nil {
			s = net.JoinHostPort(strings.Trim(s, "[]"), "53")
		}
		cleaned = append(cleaned, s)
	}
	dnsMu.Lock()
	dnsServers = cleaned
	dnsMu.Unlock()

	if len(cleaned) > 0 {
		dnsInstallOnce.Do(installDNSResolverHook)
	}
}

func installDNSResolverHook() {
	origDial := net.DefaultResolver.Dial
	net.DefaultResolver.PreferGo = true
	net.DefaultResolver.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		dnsMu.RLock()
		servers := append([]string(nil), dnsServers...)
		dnsMu.RUnlock()

		var d net.Dialer
		for _, srv := range servers {
			conn, err := d.DialContext(ctx, network, srv)
			if err == nil {
				return conn, nil
			}
		}
		if origDial != nil {
			return origDial(ctx, network, address)
		}
		return d.DialContext(ctx, network, address)
	}
}

// ValidateStateDir validates and cleans a sandbox state directory path.
// It rejects empty paths, relative paths, paths containing ".." segments,
// and filesystem roots.
func ValidateStateDir(stateDir string) (string, error) {
	raw := strings.TrimSpace(stateDir)
	if raw == "" {
		return "", errors.New("stateDir is required")
	}
	// Reject explicit parent-directory traversal segments before cleaning.
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", fmt.Errorf("stateDir must not contain '..' traversal segments: %q", raw)
		}
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("stateDir must be an absolute path: %q", raw)
	}
	cleaned := filepath.Clean(raw)
	if cleaned == string(filepath.Separator) || cleaned == filepath.VolumeName(cleaned)+string(filepath.Separator) {
		return "", fmt.Errorf("stateDir must not be filesystem root: %q", cleaned)
	}
	return cleaned, nil
}

// PrepareSandboxEnv creates tmp/cache directories under stateDir and sets
// TMPDIR, HOME, XDG_CONFIG_HOME, and XDG_CACHE_HOME only if they differ from
// the current process environment (minimizing concurrent setenv calls in a
// multithreaded c-shared process).
func PrepareSandboxEnv(stateDir string) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	cleaned, err := ValidateStateDir(stateDir)
	if err != nil {
		return err
	}
	tmpDir := filepath.Join(cleaned, "tmp")
	cacheDir := filepath.Join(cleaned, "cache")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}

	sandboxEnvMu.Lock()
	defer sandboxEnvMu.Unlock()
	setEnvIfChanged("TMPDIR", tmpDir)
	setEnvIfChanged("HOME", cleaned)
	setEnvIfChanged("XDG_CONFIG_HOME", cleaned)
	setEnvIfChanged("XDG_CACHE_HOME", cacheDir)
	return nil
}

func setEnvIfChanged(key, val string) {
	if os.Getenv(key) != val {
		_ = os.Setenv(key, val)
	}
}

func getHooks() (func() ([]net.Interface, error), func(string, ...string) (netip.Addr, bool), []string) {
	hooksMu.RLock()
	defer hooksMu.RUnlock()
	extra := append([]string(nil), extraProbeTargets...)
	return systemInterfacesFn, outboundProbeFn, extra
}

func ohosInterfaces() ([]netmon.Interface, error) {
	sysIfsFn, probeFn, extraTargets := getHooks()

	v4Targets := append([]string{"114.114.114.114:53", "8.8.8.8:53"}, extraTargets...)
	v6Targets := append([]string{"[2400:3200::1]:53", "[2001:4860:4860::8888]:53"}, extraTargets...)

	if ifs, err := sysIfsFn(); err == nil && len(ifs) > 0 {
		ret := make([]netmon.Interface, len(ifs))
		for i := range ifs {
			ret[i].Interface = &ifs[i]
		}
		updateDefaultRouteFromInterfaces(ifs, probeFn, v4Targets, v6Targets)
		return ret, nil
	}

	var addrs []net.Addr
	if ip, ok := probeFn("udp4", v4Targets...); ok {
		addrs = append(addrs, &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(24, 32)})
	}
	if ip, ok := probeFn("udp6", v6Targets...); ok {
		addrs = append(addrs, &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(64, 128)})
	}

	res := make([]netmon.Interface, 0, 2)
	if len(addrs) > 0 {
		updateDefaultRouteInterface("ohos0")
		res = append(res, netmon.Interface{
			Interface: &net.Interface{
				Index: 2,
				MTU:   1500,
				Name:  "ohos0",
				Flags: net.FlagUp | net.FlagRunning | net.FlagMulticast,
			},
			AltAddrs: addrs,
		})
	} else {
		updateDefaultRouteInterface("")
	}

	res = append(res, netmon.Interface{
		Interface: &net.Interface{
			Index: 1,
			MTU:   65536,
			Name:  "lo",
			Flags: net.FlagUp | net.FlagLoopback | net.FlagRunning,
		},
		AltAddrs: []net.Addr{
			&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)},
			&net.IPNet{IP: net.IPv6loopback, Mask: net.CIDRMask(128, 128)},
		},
	})
	return res, nil
}

func updateDefaultRouteFromInterfaces(
	ifs []net.Interface,
	probeFn func(string, ...string) (netip.Addr, bool),
	v4Targets, v6Targets []string,
) {
	probeIP, ok := probeFn("udp4", v4Targets...)
	if !ok {
		probeIP, ok = probeFn("udp6", v6Targets...)
	}
	if ok {
		for _, ifc := range ifs {
			addrs, err := ifc.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if addr, okAddr := netip.AddrFromSlice(ip); okAddr && addr.Unmap() == probeIP.Unmap() {
					updateDefaultRouteInterface(ifc.Name)
					return
				}
			}
		}
	}
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp != 0 && ifc.Flags&net.FlagLoopback == 0 {
			updateDefaultRouteInterface(ifc.Name)
			return
		}
	}
	updateDefaultRouteInterface("")
}

// defaultProbeOutboundIP asks the kernel routing table for the outbound source
// IP without transmitting any packets on the wire.
func defaultProbeOutboundIP(network string, targets ...string) (netip.Addr, bool) {
	d := net.Dialer{Timeout: 2 * time.Second}
	for _, target := range targets {
		c, err := d.Dial(network, target)
		if err != nil {
			continue
		}
		ua, ok := c.LocalAddr().(*net.UDPAddr)
		_ = c.Close()
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(ua.IP)
		if !ok {
			continue
		}
		ip = ip.Unmap()
		if ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		return ip, true
	}
	return netip.Addr{}, false
}
