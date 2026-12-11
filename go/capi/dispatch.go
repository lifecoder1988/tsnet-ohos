package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lifecoder1988/tsnet-ohos/go/engine"
	"github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"
)

const (
	errCodeInvalidArgument = "INVALID_ARGUMENT"
	errCodeNotStarted      = "NOT_STARTED"
	errCodeTimeout         = "TIMEOUT"
	errCodeCancelled       = "CANCELLED"
	errCodePaused          = "PAUSED"
	errCodeInternalPanic   = "INTERNAL_PANIC"
	errCodeNativeFailure   = "NATIVE_FAILURE"
)

const maxConfigJSONBytes = 1 << 20 // 1 MiB

var (
	redactTSKeyRe = regexp.MustCompile(`tskey-[A-Za-z0-9_-]+`)
	redactBasicRe = regexp.MustCompile(`(?i)Basic\s+[A-Za-z0-9+/=]+`)
)

type envelope struct {
	OK    bool            `json:"ok"`
	Code  string          `json:"code,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

func marshalEnvelope(data any, code string, err error) string {
	var env envelope
	if err != nil {
		env.Code = code
		if env.Code == "" {
			env.Code = classifyErrorCode(err)
		}
		env.Error = redactSensitiveText(err.Error())
	} else {
		env.OK = true
		if data != nil {
			raw, mErr := json.Marshal(data)
			if mErr != nil {
				env.OK = false
				env.Code = errCodeNativeFailure
				env.Error = redactSensitiveText(mErr.Error())
			} else {
				env.Data = raw
			}
		}
	}
	b, mErr := json.Marshal(env)
	if mErr != nil {
		return `{"ok":false,"code":"NATIVE_FAILURE","error":"failed to serialize response envelope"}`
	}
	return string(b)
}

func classifyErrorCode(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errCodeTimeout
	case errors.Is(err, context.Canceled):
		return errCodeCancelled
	case errors.Is(err, engine.ErrEnginePaused):
		return errCodePaused
	default:
		return errCodeNativeFailure
	}
}

func redactSensitiveText(s string) string {
	if s == "" {
		return s
	}
	s = redactTSKeyRe.ReplaceAllString(s, "tskey-***")
	s = redactBasicRe.ReplaceAllString(s, "Basic ***")
	return s
}

// controller serializes lifecycle transitions across the C-ABI boundary using
// generation tokens and cancellable in-flight startup contexts so concurrent
// start/stop/clearState calls can never leak zombie engines or corrupt stateDir.
type controller struct {
	initOnce sync.Once
	initFn   func()
	logf     func(format string, args ...any)
	// Optional test override for engine.Config.NodeFactory.
	defaultNodeFactory func(engine.NodeOptions) (engine.Node, error)

	eventMu   sync.RWMutex
	eventSink func(eventJSON string)

	opMu sync.Mutex

	mu          sync.Mutex
	generation  uint64
	active      *engine.Engine
	lastDir     string
	startCancel context.CancelFunc
}

func newController(initFn func(), logf func(string, ...any)) *controller {
	return &controller{
		initFn: initFn,
		logf:   logf,
	}
}

func (c *controller) SetEventSink(fn func(eventJSON string)) {
	c.eventMu.Lock()
	c.eventSink = fn
	c.eventMu.Unlock()
}

func (c *controller) dispatchEvent(ev engine.Event) {
	c.eventMu.RLock()
	sink := c.eventSink
	c.eventMu.RUnlock()
	if sink == nil {
		return
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	sink(string(raw))
}

func (c *controller) ensureInit() {
	c.initOnce.Do(func() {
		if c.initFn != nil {
			c.initFn()
		} else {
			ohoscompat.Init()
		}
	})
}

func (c *controller) currentEngine() (*engine.Engine, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active == nil {
		return nil, errors.New("tsnet engine not started")
	}
	return c.active, nil
}

func (c *controller) Start(cfgJSON string) (ret string) {
	defer recoverDispatch("tsnet_start", c.logf, &ret)

	if len(cfgJSON) == 0 {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("config JSON is required"))
	}
	if len(cfgJSON) > maxConfigJSONBytes {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("config JSON exceeds maximum size"))
	}

	var cfg engine.Config
	if err := json.Unmarshal([]byte(cfgJSON), &cfg); err != nil {
		return marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("invalid config JSON: %w", err))
	}
	if _, err := ohoscompat.ValidateStateDir(cfg.StateDir); err != nil {
		return marshalEnvelope(nil, errCodeInvalidArgument, err)
	}

	c.ensureInit()

	c.mu.Lock()
	c.generation++
	myGen := c.generation
	if c.startCancel != nil {
		c.startCancel()
	}
	c.mu.Unlock()

	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	if c.generation != myGen {
		c.mu.Unlock()
		return marshalEnvelope(nil, errCodeCancelled, context.Canceled)
	}
	old := c.active
	c.active = nil
	c.mu.Unlock()

	if old != nil {
		_ = old.Close()
	}

	if err := ohoscompat.PrepareSandboxEnv(cfg.StateDir); err != nil {
		return marshalEnvelope(nil, errCodeNativeFailure, err)
	}

	if cfg.Logf == nil && c.logf != nil {
		cfg.Logf = func(format string, args ...any) {
			c.logf("%s", redactSensitiveText(fmt.Sprintf(format, args...)))
		}
	}
	if cfg.EventHandler == nil {
		cfg.EventHandler = c.dispatchEvent
	}
	if cfg.NodeFactory == nil && c.defaultNodeFactory != nil {
		cfg.NodeFactory = c.defaultNodeFactory
	}

	eng, err := engine.New(cfg)
	if err != nil {
		return marshalEnvelope(nil, errCodeInvalidArgument, err)
	}

	timeout := engine.DefaultStartTimeout
	if cfg.StartTimeoutMs > 0 {
		timeout = time.Duration(cfg.StartTimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)

	c.mu.Lock()
	if c.generation != myGen {
		c.mu.Unlock()
		cancel()
		_ = eng.Close()
		return marshalEnvelope(nil, errCodeCancelled, context.Canceled)
	}
	c.startCancel = cancel
	c.lastDir = cfg.StateDir
	c.mu.Unlock()

	snap, startErr := eng.Start(ctx)
	cancel()

	c.mu.Lock()
	c.startCancel = nil
	if startErr != nil || c.generation != myGen {
		superseded := c.generation != myGen
		c.mu.Unlock()
		_ = eng.Close()
		if superseded {
			return marshalEnvelope(nil, errCodeCancelled, context.Canceled)
		}
		return marshalEnvelope(nil, classifyErrorCode(startErr), startErr)
	}
	c.active = eng
	c.mu.Unlock()

	return marshalEnvelope(snap, "", nil)
}

func (c *controller) Status() (ret string) {
	defer recoverDispatch("tsnet_status", c.logf, &ret)

	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(engine.StatusSnapshot{State: engine.StateStopped}, "", nil)
	}
	return marshalEnvelope(eng.Status(), "", nil)
}

func (c *controller) NotifyNetworkChange() (ret string) {
	defer recoverDispatch("tsnet_notify_network_change", c.logf, &ret)

	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(nil, errCodeNotStarted, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return marshalEnvelope(eng.NotifyNetworkChange(ctx), "", nil)
}

func (c *controller) Pause() (ret string) {
	defer recoverDispatch("tsnet_pause", c.logf, &ret)

	c.mu.Lock()
	if c.startCancel != nil {
		c.startCancel()
	}
	eng := c.active
	c.mu.Unlock()

	if eng == nil {
		return marshalEnvelope(engine.StatusSnapshot{State: engine.StateStopped}, "", nil)
	}
	return marshalEnvelope(eng.Pause(), "", nil)
}

func (c *controller) Resume() (ret string) {
	defer recoverDispatch("tsnet_resume", c.logf, &ret)

	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(nil, errCodeNotStarted, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return marshalEnvelope(eng.Resume(ctx), "", nil)
}

func (c *controller) Fetch(reqJSON string) (ret string) {
	defer recoverDispatch("tsnet_fetch", c.logf, &ret)

	if len(reqJSON) == 0 {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("fetch request JSON is required"))
	}
	if len(reqJSON) > maxConfigJSONBytes {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("fetch request JSON exceeds maximum size"))
	}
	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(nil, errCodeNotStarted, err)
	}
	var req engine.FetchRequest
	if err := json.Unmarshal([]byte(reqJSON), &req); err != nil {
		return marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("invalid fetch request JSON: %w", err))
	}
	resp, err := eng.Fetch(context.Background(), req)
	if err != nil {
		return marshalEnvelope(nil, classifyErrorCode(err), err)
	}
	return marshalEnvelope(resp, "", nil)
}

func (c *controller) OpenForward(targetAddr string) (ret string) {
	defer recoverDispatch("tsnet_open_forward", c.logf, &ret)

	if strings.TrimSpace(targetAddr) == "" {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("targetAddr is required"))
	}
	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(nil, errCodeNotStarted, err)
	}
	info, err := eng.OpenForward(targetAddr)
	if err != nil {
		return marshalEnvelope(nil, classifyErrorCode(err), err)
	}
	return marshalEnvelope(info, "", nil)
}

func (c *controller) CloseForward(forwardID string) (ret string) {
	defer recoverDispatch("tsnet_close_forward", c.logf, &ret)

	if strings.TrimSpace(forwardID) == "" {
		return marshalEnvelope(nil, errCodeInvalidArgument, errors.New("forwardId is required"))
	}
	eng, err := c.currentEngine()
	if err != nil {
		return marshalEnvelope(nil, errCodeNotStarted, err)
	}
	if err := eng.CloseForward(forwardID); err != nil {
		return marshalEnvelope(nil, classifyErrorCode(err), err)
	}
	return marshalEnvelope(eng.Status(), "", nil)
}

func (c *controller) ClearState(stateDir string) (ret string) {
	defer recoverDispatch("tsnet_clear_state", c.logf, &ret)

	c.mu.Lock()
	if c.startCancel != nil {
		c.startCancel()
	}
	c.mu.Unlock()

	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	eng := c.active
	fallbackDir := c.lastDir
	c.mu.Unlock()

	if eng != nil {
		if err := eng.ClearState(); err != nil {
			return marshalEnvelope(nil, errCodeNativeFailure, err)
		}
		return marshalEnvelope(eng.Status(), "", nil)
	}

	targetDir := strings.TrimSpace(stateDir)
	if targetDir == "" {
		targetDir = fallbackDir
	}
	if targetDir == "" {
		return marshalEnvelope(nil, errCodeNotStarted, errors.New("tsnet engine not started and no stateDir provided"))
	}
	if err := engine.ClearStateDir(targetDir); err != nil {
		return marshalEnvelope(nil, errCodeInvalidArgument, err)
	}
	return marshalEnvelope(engine.StatusSnapshot{State: engine.StateStopped}, "", nil)
}

func (c *controller) Stop() (ret string) {
	defer recoverDispatch("tsnet_stop", c.logf, &ret)

	c.mu.Lock()
	c.generation++
	if c.startCancel != nil {
		c.startCancel()
	}
	c.mu.Unlock()

	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	eng := c.active
	c.active = nil
	c.mu.Unlock()

	if eng != nil {
		if err := eng.Close(); err != nil {
			return marshalEnvelope(nil, errCodeNativeFailure, err)
		}
	}
	return marshalEnvelope(engine.StatusSnapshot{State: engine.StateStopped}, "", nil)
}

func recoverDispatch(op string, logf func(string, ...any), ret *string) {
	if r := recover(); r != nil {
		if logf != nil {
			logf("recovered panic in %s: %v", op, r)
		}
		*ret = marshalEnvelope(nil, errCodeInternalPanic, fmt.Errorf("%s panicked: %v", op, r))
	}
}

func main() {}
