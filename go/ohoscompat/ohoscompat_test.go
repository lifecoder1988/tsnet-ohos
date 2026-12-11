package ohoscompat

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOhosInterfacesFallbackWhenNetlinkDenied(t *testing.T) {
	origIfs := systemInterfacesFn
	origProbe := outboundProbeFn
	t.Cleanup(func() {
		systemInterfacesFn = origIfs
		outboundProbeFn = origProbe
	})

	systemInterfacesFn = func() ([]net.Interface, error) {
		return nil, errors.New("route ip+net: netlinkrib: permission denied")
	}
	outboundProbeFn = func(network string, _ ...string) (netip.Addr, bool) {
		if network == "udp4" {
			return netip.MustParseAddr("192.168.50.40"), true
		}
		return netip.Addr{}, false
	}

	ifaces, err := ohosInterfaces()
	if err != nil {
		t.Fatalf("ohosInterfaces returned error: %v", err)
	}
	if len(ifaces) != 2 {
		t.Fatalf("expected 2 synthetic interfaces (ohos0 + lo), got %d", len(ifaces))
	}
	if ifaces[0].Name != "ohos0" {
		t.Fatalf("expected first interface ohos0, got %q", ifaces[0].Name)
	}
	addrs, err := ifaces[0].Addrs()
	if err != nil || len(addrs) != 1 {
		t.Fatalf("expected 1 address on ohos0, got %v (err=%v)", addrs, err)
	}
	if ifaces[1].Name != "lo" {
		t.Fatalf("expected loopback fallback interface lo, got %q", ifaces[1].Name)
	}
}

func TestOhosInterfacesFallbackOfflineStillReturnsLoopback(t *testing.T) {
	origIfs := systemInterfacesFn
	origProbe := outboundProbeFn
	t.Cleanup(func() {
		systemInterfacesFn = origIfs
		outboundProbeFn = origProbe
	})

	systemInterfacesFn = func() ([]net.Interface, error) {
		return nil, errors.New("permission denied")
	}
	outboundProbeFn = func(_ string, _ ...string) (netip.Addr, bool) {
		return netip.Addr{}, false
	}

	ifaces, err := ohosInterfaces()
	if err != nil {
		t.Fatalf("ohosInterfaces returned error offline: %v", err)
	}
	if len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatalf("expected only lo when offline, got %+v", ifaces)
	}
}

func TestLoadSystemCertsAndPrepareSandboxEnv(t *testing.T) {
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "tsnet-ohos-test-root"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(dir, "cacert.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(pemPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SSL_CERT_FILE", "")
	if !LoadSystemCerts(pemPath) {
		t.Fatalf("expected LoadSystemCerts to load test certificate bundle")
	}
	if got := os.Getenv("SSL_CERT_FILE"); got != pemPath {
		t.Fatalf("expected SSL_CERT_FILE=%q, got %q", pemPath, got)
	}

	stateDir := filepath.Join(dir, "state")
	if err := PrepareSandboxEnv(stateDir); err != nil {
		t.Fatalf("PrepareSandboxEnv failed: %v", err)
	}
	if got := os.Getenv("TMPDIR"); got != filepath.Join(stateDir, "tmp") {
		t.Fatalf("unexpected TMPDIR: %q", got)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "tmp")); err != nil {
		t.Fatalf("tmp dir missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "cache")); err != nil {
		t.Fatalf("cache dir missing: %v", err)
	}
}
