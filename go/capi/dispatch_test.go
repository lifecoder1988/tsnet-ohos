package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lifecoder1988/tsnet-ohos/go/engine"
)

type capiFakeNode struct {
	blockCh     chan struct{}
	panicOnDial bool
	mu          sync.Mutex
	closed      bool
}

func (f *capiFakeNode) Start(ctx context.Context) (engine.NodeInfo, error) {
	if f.blockCh != nil {
		select {
		case <-f.blockCh:
		case <-ctx.Done():
			return engine.NodeInfo{}, ctx.Err()
		}
	}
	return engine.NodeInfo{
		TailnetIPs:     []string{"100.64.1.2"},
		MagicDNSSuffix: "capi.ts.net",
	}, nil
}

func (f *capiFakeNode) Dial(_ context.Context, _, _ string) (net.Conn, error) {
	if f.panicOnDial {
		panic("boom")
	}
	return nil, context.Canceled
}

func (f *capiFakeNode) Info() engine.NodeInfo {
	return engine.NodeInfo{
		TailnetIPs:     []string{"100.64.1.2"},
		MagicDNSSuffix: "capi.ts.net",
	}
}

func (f *capiFakeNode) NotifyNetworkChange() {}

func (f *capiFakeNode) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func decodeEnv(t *testing.T, raw string) envelope {
	t.Helper()
	var env envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatalf("invalid envelope JSON %q: %v", raw, err)
	}
	return env
}

func TestControllerStopCancelsInFlightStartWithoutZombie(t *testing.T) {
	t.Setenv("TMPDIR", os.Getenv("TMPDIR"))
	t.Setenv("HOME", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", os.Getenv("XDG_CONFIG_HOME"))
	t.Setenv("XDG_CACHE_HOME", os.Getenv("XDG_CACHE_HOME"))

	blockCh := make(chan struct{})
	ctrl := newController(func() {}, nil)
	ctrl.defaultNodeFactory = func(engine.NodeOptions) (engine.Node, error) {
		return &capiFakeNode{blockCh: blockCh}, nil
	}

	dir := t.TempDir()
	cfgBytes, _ := json.Marshal(map[string]any{
		"stateDir": dir,
		"hostname": "zombie-test",
	})

	startResCh := make(chan string, 1)
	go func() {
		startResCh <- ctrl.Start(string(cfgBytes))
	}()

	time.Sleep(30 * time.Millisecond)
	stopEnv := decodeEnv(t, ctrl.Stop())
	if !stopEnv.OK {
		t.Fatalf("expected Stop to succeed, got: %+v", stopEnv)
	}

	startEnv := decodeEnv(t, <-startResCh)
	if startEnv.OK {
		t.Fatalf("expected cancelled in-flight Start to fail, got OK")
	}
	if startEnv.Code != errCodeCancelled {
		t.Fatalf("expected CANCELLED error code, got %q (%s)", startEnv.Code, startEnv.Error)
	}

	// Verify no zombie engine remains active.
	statusEnv := decodeEnv(t, ctrl.Status())
	if !statusEnv.OK {
		t.Fatalf("Status failed: %+v", statusEnv)
	}
	var snap engine.StatusSnapshot
	_ = json.Unmarshal(statusEnv.Data, &snap)
	if snap.State != engine.StateStopped || snap.HTTPProxyAddr != "" {
		t.Fatalf("expected clean stopped snapshot with no zombie proxy, got: %+v", snap)
	}
}

func TestControllerClearStateWorksWhenStopped(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "tsnet")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "tailscaled.state"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctrl := newController(func() {}, nil)
	env := decodeEnv(t, ctrl.ClearState(dir))
	if !env.OK {
		t.Fatalf("expected ClearState(dir) to succeed while stopped, got: %+v", env)
	}
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed, err=%v", sub, err)
	}
}

func TestControllerRejectsInvalidAndRedactsSecrets(t *testing.T) {
	ctrl := newController(func() {}, nil)

	env := decodeEnv(t, ctrl.Start(""))
	if env.OK || env.Code != errCodeInvalidArgument {
		t.Fatalf("expected INVALID_ARGUMENT for empty config, got: %+v", env)
	}

	env = decodeEnv(t, ctrl.Start(`{"stateDir":"relative/bad"}`))
	if env.OK || env.Code != errCodeInvalidArgument {
		t.Fatalf("expected INVALID_ARGUMENT for relative stateDir, got: %+v", env)
	}

	redacted := redactSensitiveText("auth failed for tskey-auth-k12345ABC-999 and Basic dXNlcnBhc3M=")
	if strings.Contains(redacted, "k12345ABC") || strings.Contains(redacted, "dXNlcnBhc3M") {
		t.Fatalf("secret leaked in redacted text: %q", redacted)
	}
}

func TestRecoverDispatchPreventsPanicCrash(t *testing.T) {
	call := func() (ret string) {
		defer recoverDispatch("test_op", nil, &ret)
		panic("simulated crash with tskey-auth-SECRET123")
	}
	env := decodeEnv(t, call())
	if env.OK || env.Code != errCodeInternalPanic {
		t.Fatalf("expected INTERNAL_PANIC envelope, got: %+v", env)
	}
	if strings.Contains(env.Error, "SECRET123") {
		t.Fatalf("secret leaked in panic envelope: %q", env.Error)
	}
}

func TestControllerEventSinkAndForwardLifecycle(t *testing.T) {
	t.Setenv("TMPDIR", os.Getenv("TMPDIR"))
	t.Setenv("HOME", os.Getenv("HOME"))
	t.Setenv("XDG_CONFIG_HOME", os.Getenv("XDG_CONFIG_HOME"))
	t.Setenv("XDG_CACHE_HOME", os.Getenv("XDG_CACHE_HOME"))

	var mu sync.Mutex
	var rawEvents []string

	ctrl := newController(func() {}, nil)
	ctrl.defaultNodeFactory = func(engine.NodeOptions) (engine.Node, error) {
		return &capiFakeNode{}, nil
	}
	ctrl.SetEventSink(func(evJSON string) {
		mu.Lock()
		rawEvents = append(rawEvents, evJSON)
		mu.Unlock()
	})

	dir := t.TempDir()
	cfgBytes, _ := json.Marshal(map[string]any{
		"stateDir": dir,
		"hostname": "capi-v05",
	})
	startEnv := decodeEnv(t, ctrl.Start(string(cfgBytes)))
	if !startEnv.OK {
		t.Fatalf("Start failed: %+v", startEnv)
	}
	defer ctrl.Stop()

	// Open and close a local TCP port forward via CAPI dispatcher.
	openEnv := decodeEnv(t, ctrl.OpenForward("db.capi.ts.net:5432"))
	if !openEnv.OK {
		t.Fatalf("OpenForward failed: %+v", openEnv)
	}
	var fwd engine.ForwardInfo
	if err := json.Unmarshal(openEnv.Data, &fwd); err != nil {
		t.Fatal(err)
	}
	if fwd.ID == "" || fwd.LocalPort <= 0 {
		t.Fatalf("unexpected ForwardInfo: %+v", fwd)
	}

	closeEnv := decodeEnv(t, ctrl.CloseForward(fwd.ID))
	if !closeEnv.OK {
		t.Fatalf("CloseForward failed: %+v", closeEnv)
	}

	// Verify state_changed events were emitted through SetEventSink.
	mu.Lock()
	eventCount := len(rawEvents)
	mu.Unlock()
	if eventCount == 0 {
		t.Fatalf("expected push events via SetEventSink, got 0")
	}
}
