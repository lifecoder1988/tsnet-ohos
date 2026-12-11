//go:build cgo && ohos

// Package main exports the C ABI for libtsnet_ohos.so on HarmonyOS NEXT.
package main

/*
#include <stdlib.h>

extern void ohos_hilog_write_private(int level, const char* tag, const char* msg);
extern void ohos_dispatch_event_json(const char* event_json);
*/
import "C"

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"unsafe"

	"github.com/lifecoder1988/tsnet-ohos/go/ohoscompat"
)

const mobileMemoryLimitBytes = 64 << 20 // 64 MiB soft GC target for mobile sandboxes

var defaultController *controller

func init() {
	if runtime.NumCPU() > 2 {
		runtime.GOMAXPROCS(2)
	}
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(mobileMemoryLimitBytes)

	defaultController = newController(ohoscompat.Init, hilogPrintf)
	defaultController.SetEventSink(dispatchNativeEvent)
}

func hilogPrintf(format string, args ...any) {
	msg := redactSensitiveText(fmt.Sprintf(format, args...))
	cTag := C.CString("TsnetOhos")
	cMsg := C.CString(msg)
	C.ohos_hilog_write_private(4, cTag, cMsg)
	C.free(unsafe.Pointer(cTag))
	C.free(unsafe.Pointer(cMsg))
}

func dispatchNativeEvent(eventJSON string) {
	cMsg := C.CString(eventJSON)
	C.ohos_dispatch_event_json(cMsg)
	C.free(unsafe.Pointer(cMsg))
}

func toCString(s string) *C.char {
	return C.CString(s)
}

func recoverCBridge(op string, ret **C.char) {
	if r := recover(); r != nil {
		hilogPrintf("recovered panic in %s: %v", op, r)
		*ret = toCString(marshalEnvelope(nil, errCodeInternalPanic, fmt.Errorf("%s panicked: %v", op, r)))
	}
}

//export tsnet_start
func tsnet_start(cfgJSON *C.char) (ret *C.char) {
	defer recoverCBridge("tsnet_start", &ret)
	if cfgJSON == nil {
		return toCString(marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("cfgJSON is null")))
	}
	return toCString(defaultController.Start(C.GoString(cfgJSON)))
}

//export tsnet_status
func tsnet_status() (ret *C.char) {
	defer recoverCBridge("tsnet_status", &ret)
	return toCString(defaultController.Status())
}

//export tsnet_notify_network_change
func tsnet_notify_network_change() (ret *C.char) {
	defer recoverCBridge("tsnet_notify_network_change", &ret)
	return toCString(defaultController.NotifyNetworkChange())
}

//export tsnet_pause
func tsnet_pause() (ret *C.char) {
	defer recoverCBridge("tsnet_pause", &ret)
	return toCString(defaultController.Pause())
}

//export tsnet_resume
func tsnet_resume() (ret *C.char) {
	defer recoverCBridge("tsnet_resume", &ret)
	return toCString(defaultController.Resume())
}

//export tsnet_fetch
func tsnet_fetch(reqJSON *C.char) (ret *C.char) {
	defer recoverCBridge("tsnet_fetch", &ret)
	if reqJSON == nil {
		return toCString(marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("reqJSON is null")))
	}
	return toCString(defaultController.Fetch(C.GoString(reqJSON)))
}

//export tsnet_open_forward
func tsnet_open_forward(targetAddr *C.char) (ret *C.char) {
	defer recoverCBridge("tsnet_open_forward", &ret)
	if targetAddr == nil {
		return toCString(marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("targetAddr is null")))
	}
	return toCString(defaultController.OpenForward(C.GoString(targetAddr)))
}

//export tsnet_close_forward
func tsnet_close_forward(forwardID *C.char) (ret *C.char) {
	defer recoverCBridge("tsnet_close_forward", &ret)
	if forwardID == nil {
		return toCString(marshalEnvelope(nil, errCodeInvalidArgument, fmt.Errorf("forwardID is null")))
	}
	return toCString(defaultController.CloseForward(C.GoString(forwardID)))
}

//export tsnet_clear_state
func tsnet_clear_state() (ret *C.char) {
	defer recoverCBridge("tsnet_clear_state", &ret)
	return toCString(defaultController.ClearState(""))
}

//export tsnet_clear_state_dir
func tsnet_clear_state_dir(stateDir *C.char) (ret *C.char) {
	defer recoverCBridge("tsnet_clear_state_dir", &ret)
	dir := ""
	if stateDir != nil {
		dir = C.GoString(stateDir)
	}
	return toCString(defaultController.ClearState(dir))
}

//export tsnet_stop
func tsnet_stop() (ret *C.char) {
	defer recoverCBridge("tsnet_stop", &ret)
	return toCString(defaultController.Stop())
}
