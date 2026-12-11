# Changelog

## 0.2.0

- Rewrote HarmonyOS N-API bridge in pure C11 (`tsnet_napi.c`), removing `libc++_shared.so` (1.2 MB), eliminating leaked `_Unwind_*` symbols and host `DT_RUNPATH`, and moving blocking Go calls off HarmonyOS's shared 4-thread libuv pool onto bounded detached worker threads with `napi_threadsafe_function`.
- Enabled Tailscale `ts_omit_*` build tags (including `ts_omit_logtail` to prevent telemetry uploads and strip desktop/server bloat) plus linker version script exporting only `tsnet_*`.
- Hardened Go engine and CAPI lifecycle: panic recovery at all C-ABI and goroutine boundaries, serialized generation-aware start/stop/clearState, single-flight start isolation, `paused` state with proxy teardown and credential/realm rotation on resume, online `netmon.InjectEvent()` on Wi-Fi/5G handoff, post-DNS loopback/SSRF blocking, RFC 9110 hop-by-hop stripping, and connection tracking/limits.
- Hardened ArkTS SDK: fixed Release HAR obfuscation and ABI packaging, added `HarmonyAppProxy.handleArkWebHttpAuth()` (per-launch random realm defense against 401 spoofing) and `isBlockedLoopbackUrl()`, added `netConnectionPropertiesChange` observation, added `TsnetErrorCode` taxonomy, lowered `compatibleSdkVersion` to `5.0.0(12)`, and added `THIRD_PARTY_LICENSES.md`.

## 0.1.0

- Initial release with `go/ohoscompat`, `go/engine`, `go/capi`, and HarmonyOS `@tsnet/ohos` HAR + Demo HAP.
