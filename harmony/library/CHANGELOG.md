# Changelog

## 0.5.0

- **Zero-Cold-Start Lazy `dlopen`**: `libtsnet_ohos_napi.so` no longer links `libtsnet_ohos.so` via `DT_NEEDED`; the 17 MB Go runtime is lazily `dlopen()`-ed on a background worker thread on first `start()`, keeping HarmonyOS app cold-start overhead near zero.
- **Real-Time Push Event Stream (`WatchIPNBus` -> N-API TSFN)**: Added `TsnetClient.onEvent()` delivering live `state_changed`, `auth_url` (unlocking interactive OAuth/QR login), `peers_updated` (Direct vs DERP diagnostics), and `health_changed` events without polling.
- **Non-Invasive Data Plane (`fetch` & `openForward`)**:
  - `TsnetClient.fetch()` executes HTTP/HTTPS requests directly over `tsnet` with zero global `setAppHttpProxy` pollution and zero `407` callback boilerplate.
  - `TsnetClient.openForward("host:port")` maps any Tailnet TCP endpoint onto `127.0.0.1:<port>` for seamless compatibility with HarmonyOS `TCPSocket`, SSH, DB drivers, gRPC, and 3rd-party C++/Rust SDKs.
- **Hardware-Backed HUKS Encrypted `StateStore` & Credential Isolation**:
  - Added `HarmonyHuksKeyStore.deriveStateKeyBase64()` (non-exportable TEE HMAC-SHA256 master key) paired with Go `EncryptedFileStore` (AES-256-GCM + atomic writes + legacy plaintext migration).
  - Stripped `proxyPassword` from broadcasted `TsnetStatus` objects and added proxy auth-failure throttling.
- **Exit Node Support**: Added `exitNode` and `exitNodeAllowLanAccess` options wired to `LocalClient.EditPrefs`.

## 0.2.0

- Pure C11 N-API rewrite (removed `libc++_shared.so`, `_Unwind_*` leaks, and host `DT_RUNPATH`), `ts_omit_*` trimming, generation-serialized CAPI, `paused` state with credential/realm rotation, `netmon.InjectEvent()` roaming, ArkWeb safe auth helper, and Release HAR/ELF verification gates.

## 0.1.0

- Initial release with `go/ohoscompat`, `go/engine`, `go/capi`, and HarmonyOS `@tsnet/ohos` HAR + Demo HAP.
