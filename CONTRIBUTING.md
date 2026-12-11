# Contributing to tsnet-ohos

Thank you for your interest in contributing to **tsnet-ohos**!

## Development Setup

1. **Go** 1.27+ (or Go 1.24+ with `GOTOOLCHAIN=auto`; `tailscale.com v1.106.4` requires Go `1.27.4`)
2. **DevEco Studio** or **HarmonyOS Command Line Tools** (OpenHarmony NDK + `ohpm` + `hvigorw`; HAR targets HarmonyOS `5.0.0(12)`+)

## Running Verification Locally

### Windows (PowerShell)
```powershell
powershell -ExecutionPolicy Bypass -File scripts/verify.ps1
```

### macOS / Linux
```sh
./scripts/verify.sh
```

This runs:
1. `go vet ./...` and `go test` across `go/ohoscompat`, `go/engine`, and `go/capi`
2. Cross-compilation of `libtsnet_ohos.so` for both `arm64-v8a` and `x86_64` with `ts_omit_*` feature trimming and version script
3. `@tsnet/ohos` Hypium unit tests (with empty-suite guard)
4. Release HAR (`@tsnet/ohos`) and Debug Demo HAP builds
5. Automated ELF & HAR artifact gates (`DT_SONAME [libtsnet_ohos.so]`, `DT_NEEDED`, zero `TLS_TPREL|TPOFF` relocations, zero `libc++_shared.so`, zero host `DT_RUNPATH` leak, unmangled `Index.d.ets` exports, and clean ABI packaging)

## Release Tagging

Because the Go module lives under `go/`, Go module releases must be tagged as `go/vX.Y.Z` (in addition to repository tag `vX.Y.Z`) so downstream `go get github.com/lifecoder1988/tsnet-ohos/go/ohoscompat` resolves cleanly.

## Guidelines

- Keep `go/ohoscompat` and `go/engine` free of application-specific domains or credentials.
- Never commit signing profiles, certificates, `.so` binaries, or Tailscale auth keys.
- All new routing, concurrency, or protocol behavior must include deterministic unit tests in `go/` and/or `harmony/library/src/test/`.
