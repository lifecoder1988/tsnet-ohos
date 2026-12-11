#!/bin/sh
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_ROOT="$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)"
GO_DIR="$REPO_ROOT/go"
HARMONY_DIR="$REPO_ROOT/harmony"

if [ -z "${DEVECO_SDK_HOME:-}" ] && [ -d "/Applications/DevEco-Studio.app/Contents/sdk" ]; then
  export DEVECO_SDK_HOME="/Applications/DevEco-Studio.app/Contents/sdk"
fi
if [ -d "/Applications/DevEco-Studio.app/Contents/tools" ]; then
  export PATH="/Applications/DevEco-Studio.app/Contents/tools/node/bin:/Applications/DevEco-Studio.app/Contents/tools/ohpm/bin:/Applications/DevEco-Studio.app/Contents/tools/hvigor/bin:$PATH"
fi

echo "==> [1/5] Running Go vet and race-enabled unit tests"
cd "$GO_DIR"
go vet ./...
go test -race -v -count=1 ./...

echo "==> [2/5] Building native HarmonyOS libtsnet_ohos.so (arm64-v8a + x86_64)"
"$SCRIPT_DIR/build-ohos.sh"

echo "==> [3/5] Installing ohpm dependencies and running @tsnet/ohos Hypium unit tests"
cd "$HARMONY_DIR"
ohpm install --all
hvigorw --mode module -p module=library@default -p isOhosTest=false test --no-daemon

REPORT="$HARMONY_DIR/library/.test/default/intermediates/test/coverage_data/test_result.txt"
if [ ! -f "$REPORT" ]; then
  echo "ERROR: Missing Hypium test report at $REPORT" >&2
  exit 1
fi
cat "$REPORT"
if ! grep -q "Failure: 0, Error: 0" "$REPORT" || grep -Eq "Tests run:[[:space:]]*0([^0-9]|$)" "$REPORT"; then
  echo "ERROR: Hypium tests failed or ran 0 tests" >&2
  exit 1
fi

# Remove transient Hypium .test cache before assembling Release HAR.
rm -rf "$HARMONY_DIR/library/.test"

echo "==> [4/5] Building @tsnet/ohos Release HAR and Demo Debug HAP"
hvigorw --mode module -p module=library@default -p buildMode=release assembleHar --no-daemon
hvigorw --mode module -p product=default -p buildMode=debug assembleHap --no-daemon

echo "==> [5/5] Verifying ELF hardening, RUNPATH, C11 runtime, and Release HAR public API"
READELF_BIN=""
if [ -n "${OHOS_NATIVE_HOME:-}" ]; then
  READELF_BIN="$OHOS_NATIVE_HOME/llvm/bin/llvm-readelf"
elif [ -n "${DEVECO_SDK_HOME:-}" ]; then
  READELF_BIN="$DEVECO_SDK_HOME/default/openharmony/native/llvm/bin/llvm-readelf"
fi
if [ -z "$READELF_BIN" ] || [ ! -x "$READELF_BIN" ]; then
  echo "ERROR: llvm-readelf not found" >&2
  exit 1
fi

BUILT_NAPI_SO="$HARMONY_DIR/library/build/default/intermediates/libs/default/arm64-v8a/libtsnet_ohos_napi.so"
if [ ! -f "$BUILT_NAPI_SO" ]; then
  echo "ERROR: Missing $BUILT_NAPI_SO" >&2
  exit 1
fi

DYN_INFO="$("$READELF_BIN" -d "$BUILT_NAPI_SO")"
if ! printf '%s\n' "$DYN_INFO" | grep -Eq 'NEEDED.*\[libace_napi\.z\.so\]'; then
  echo "ERROR: libtsnet_ohos_napi.so missing DT_NEEDED [libace_napi.z.so]" >&2
  exit 1
fi
if printf '%s\n' "$DYN_INFO" | grep -Eq 'NEEDED.*\[libtsnet_ohos\.so\]'; then
  echo "ERROR: libtsnet_ohos_napi.so must lazy-dlopen libtsnet_ohos.so (no eager DT_NEEDED)" >&2
  exit 1
fi
if printf '%s\n' "$DYN_INFO" | grep -q 'libc++_shared.so'; then
  echo "ERROR: libtsnet_ohos_napi.so unexpectedly links libc++_shared.so" >&2
  exit 1
fi
if printf '%s\n' "$DYN_INFO" | grep -Eq 'RUNPATH.*(/Users/|/home/|[A-Za-z]:/)'; then
  echo "ERROR: libtsnet_ohos_napi.so leaks host path in DT_RUNPATH" >&2
  exit 1
fi
if "$READELF_BIN" -r "$BUILT_NAPI_SO" | grep -Eq "TLS_TPREL|TPOFF"; then
  echo "ERROR: libtsnet_ohos_napi.so contains musl-incompatible TLS relocations" >&2
  exit 1
fi

GO_SO="$HARMONY_DIR/library/libs/arm64-v8a/libtsnet_ohos.so"
GO_SYMS="$("$READELF_BIN" --dyn-syms "$GO_SO")"
for sym in tsnet_start tsnet_fetch tsnet_open_forward tsnet_close_forward tsnet_set_event_callback tsnet_free_string; do
  if ! printf '%s\n' "$GO_SYMS" | grep -Eq "\b${sym}\b"; then
    echo "ERROR: libtsnet_ohos.so missing required exported C-ABI symbol $sym" >&2
    exit 1
  fi
done

HAR_PATH="$HARMONY_DIR/library/build/default/outputs/default/library.har"
HAR_LIST="$(tar -tzf "$HAR_PATH")"
if printf '%s\n' "$HAR_LIST" | grep -q 'x86_64/libtsnet_ohos.so'; then
  echo "ERROR: Release HAR contains unpaired x86_64/libtsnet_ohos.so" >&2
  exit 1
fi
if printf '%s\n' "$HAR_LIST" | grep -q 'libc++_shared.so'; then
  echo "ERROR: Release HAR unexpectedly bundles libc++_shared.so" >&2
  exit 1
fi
if printf '%s\n' "$HAR_LIST" | grep -q '^package/\.test/'; then
  echo "ERROR: Release HAR unexpectedly bundles transient .test artifacts" >&2
  exit 1
fi

TMP_HAR="$(mktemp -d)"
trap 'rm -rf "$TMP_HAR"' EXIT
tar -xzf "$HAR_PATH" -C "$TMP_HAR"
INDEX_FILE="$TMP_HAR/package/Index.d.ets"
if [ ! -f "$INDEX_FILE" ]; then
  INDEX_FILE="$TMP_HAR/package/Index.ets"
fi
if [ ! -f "$INDEX_FILE" ]; then
  echo "ERROR: Release HAR missing package/Index.ets" >&2
  exit 1
fi
for sym in TsnetClient HarmonyAppProxy HarmonyHuksKeyStore NativeTsnetBridge TsnetError TsnetErrorCode; do
  if ! grep -Eq "\b${sym}\b" "$INDEX_FILE"; then
    echo "ERROR: Release HAR index missing public symbol $sym" >&2
    exit 1
  fi
done
if [ ! -f "$TMP_HAR/package/THIRD_PARTY_LICENSES.md" ]; then
  echo "ERROR: Release HAR missing package/THIRD_PARTY_LICENSES.md" >&2
  exit 1
fi

ls -lh "$HAR_PATH"
echo "==> All tsnet-ohos verification checks passed!"
