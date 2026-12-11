// Package ohoscompat provides runtime compatibility shims that allow
// tailscale.com/tsnet and Go's standard net/crypto packages to run inside
// HarmonyOS NEXT (OpenHarmony) application sandboxes without modifying the
// Go compiler or requiring system VPN privileges.
package ohoscompat

import (
	"crypto/x509"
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
	initOnce sync.Once

	// Overridable in tests.
	systemInterfacesFn = net.Interfaces
	outboundProbeFn    = defaultProbeOutboundIP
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
// and also registers the parsed PEM bundle via x509.SetFallbackRoots as a
// belt-and-suspenders fallback. Returns true if at least one certificate was loaded.
func LoadSystemCerts(certFile string) bool {
	if strings.TrimSpace(certFile) == "" {
		return false
	}
	data, err := os.ReadFile(certFile)
	if err != nil || len(data) == 0 {
		return false
	}
	if os.Getenv("SSL_CERT_FILE") == "" {
		_ = os.Setenv("SSL_CERT_FILE", certFile)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return false
	}
	x509.SetFallbackRoots(pool)
	return true
}

// RegisterNetmonFallback registers a tailscale.com/net/netmon interface getter
// that uses net.Interfaces() when permitted and falls back to kernel UDP route
// table source-IP discovery when HarmonyOS SELinux blocks NETLINK_ROUTE
// ("route ip+net: netlinkrib: permission denied").
func RegisterNetmonFallback() {
	netmon.RegisterInterfaceGetter(ohosInterfaces)
}

// PrepareSandboxEnv configures TMPDIR, HOME, XDG_CONFIG_HOME, and XDG_CACHE_HOME
// inside stateDir so Go's GOOS=android runtime never attempts to write to
// /data/local/tmp (which is inaccessible inside HarmonyOS app sandboxes).
func PrepareSandboxEnv(stateDir string) error {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return nil
	}
	tmpDir := filepath.Join(stateDir, "tmp")
	cacheDir := filepath.Join(stateDir, "cache")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	_ = os.Setenv("TMPDIR", tmpDir)
	_ = os.Setenv("HOME", stateDir)
	_ = os.Setenv("XDG_CONFIG_HOME", stateDir)
	_ = os.Setenv("XDG_CACHE_HOME", cacheDir)
	return nil
}

func ohosInterfaces() ([]netmon.Interface, error) {
	if ifs, err := systemInterfacesFn(); err == nil && len(ifs) > 0 {
		ret := make([]netmon.Interface, len(ifs))
		for i := range ifs {
			ret[i].Interface = &ifs[i]
		}
		return ret, nil
	}

	var addrs []net.Addr
	if ip, ok := outboundProbeFn("udp4", "114.114.114.114:53", "8.8.8.8:53"); ok {
		addrs = append(addrs, &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(24, 32)})
	}
	if ip, ok := outboundProbeFn("udp6", "[2400:3200::1]:53", "[2001:4860:4860::8888]:53"); ok {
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
