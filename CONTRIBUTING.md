# Contributing to tsnet-ohos

Thank you for your interest in contributing to **tsnet-ohos**!

## Development Setup

1. **Go** 1.24+ (tested with Go 1.27)
2. **DevEco Studio** or **HarmonyOS Command Line Tools** (OpenHarmony NDK + `ohpm` + `hvigorw`)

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
1. `go vet ./...` and `go test -v ./...`
2. Cross-compilation of `libtsnet_ohos.so` for both `arm64-v8a` and `x86_64`
3. Automated ELF checks (`DT_SONAME [libtsnet_ohos.so]`, `DT_NEEDED`, and zero `TLS_TPREL|TPOFF` relocations)
4. `@tsnet/ohos` Hypium unit tests
5. Release HAR (`@tsnet/ohos`) and Debug Demo HAP builds

## Guidelines

- Keep `go/ohoscompat` and `go/engine` free of application-specific domains or credentials.
- Never commit signing profiles, certificates, or Tailscale auth keys.
- All new routing or protocol behavior should include deterministic unit tests in `go/` and/or `harmony/library/src/test/`.
