//go:build cgo && ohos

// Package main exports the C ABI for libtsnet_ohos.so on HarmonyOS NEXT.
package main

/*
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
	"unsafe"

	"github.com/lifecoder1988/tsnet-ohos/go/engine"
	"github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"
)

func init() {
	ohoscompat.Init()
}

var (
	mu     sync.Mutex
	active *engine.Engine
)

type envelope struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

func respond(data any, err error) *C.char {
	var env envelope
	if err != nil {
		env.Error = err.Error()
	} else {
		env.OK = true
		if data != nil {
			raw, mErr := json.Marshal(data)
			if mErr != nil {
				env.OK = false
				env.Error = mErr.Error()
			} else {
				env.Data = raw
			}
		}
	}
	b, _ := json.Marshal(env)
	return C.CString(string(b))
}

func currentEngine() (*engine.Engine, error) {
	mu.Lock()
	defer mu.Unlock()
	if active == nil {
		return nil, errors.New("tsnet engine not started")
	}
	return active, nil
}

//export tsnet_start
func tsnet_start(cfgJSON *C.char) *C.char {
	var cfg engine.Config
	if err := json.Unmarshal([]byte(C.GoString(cfgJSON)), &cfg); err != nil {
		return respond(nil, err)
	}
	if err := ohoscompat.PrepareSandboxEnv(cfg.StateDir); err != nil {
		return respond(nil, err)
	}

	eng, err := engine.New(cfg)
	if err != nil {
		return respond(nil, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), engine.DefaultStartTimeout)
	defer cancel()

	snap, err := eng.Start(ctx)
	if err != nil {
		_ = eng.Close()
		return respond(nil, err)
	}

	mu.Lock()
	old := active
	active = eng
	mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return respond(snap, nil)
}

//export tsnet_status
func tsnet_status() *C.char {
	eng, err := currentEngine()
	if err != nil {
		return respond(engine.StatusSnapshot{State: engine.StateStopped}, nil)
	}
	return respond(eng.Status(), nil)
}

//export tsnet_notify_network_change
func tsnet_notify_network_change() *C.char {
	eng, err := currentEngine()
	if err != nil {
		return respond(nil, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return respond(eng.NotifyNetworkChange(ctx), nil)
}

//export tsnet_pause
func tsnet_pause() *C.char {
	eng, err := currentEngine()
	if err != nil {
		return respond(engine.StatusSnapshot{State: engine.StateStopped}, nil)
	}
	return respond(eng.Pause(), nil)
}

//export tsnet_resume
func tsnet_resume() *C.char {
	eng, err := currentEngine()
	if err != nil {
		return respond(nil, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return respond(eng.Resume(ctx), nil)
}

//export tsnet_clear_state
func tsnet_clear_state() *C.char {
	eng, err := currentEngine()
	if err != nil {
		return respond(nil, err)
	}
	if err := eng.ClearState(); err != nil {
		return respond(nil, err)
	}
	return respond(eng.Status(), nil)
}

//export tsnet_stop
func tsnet_stop() *C.char {
	mu.Lock()
	eng := active
	active = nil
	mu.Unlock()
	if eng != nil {
		if err := eng.Close(); err != nil {
			return respond(nil, err)
		}
	}
	return respond(engine.StatusSnapshot{State: engine.StateStopped}, nil)
}

//export tsnet_free_string
func tsnet_free_string(ptr *C.char) {
	C.free(unsafe.Pointer(ptr))
}

func main() {}
