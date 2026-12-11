#!/bin/sh
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_ROOT="$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)"
GO_DIR="$REPO_ROOT/go"
LIBS_ROOT="${1:-$REPO_ROOT/harmony/library/libs}"
ABIS="${OHOS_ABIS:-arm64-v8a x86_64}"

SDK_ROOT="${DEVECO_SDK_HOME:-}"
if [ -z "$SDK_ROOT" ] && [ -d "/Applications/DevEco-Studio.app/Contents/sdk" ]; then
  SDK_ROOT="/Applications/DevEco-Studio.app/Contents/sdk"
fi

NATIVE_ROOT=""
if [ -n "$SDK_ROOT" ] && [ -x "$SDK_ROOT/default/openharmony/native/llvm/bin/clang" ]; then
  NATIVE_ROOT="$SDK_ROOT/default/openharmony/native"
fi

if [ -z "$NATIVE_ROOT" ]; then
  echo "ERROR: OpenHarmony native NDK not found. Set DEVECO_SDK_HOME." >&2
  exit 1
fi

CLANG_BIN="$NATIVE_ROOT/llvm/bin/clang"
AR_BIN="$NATIVE_ROOT/llvm/bin/llvm-ar"
READELF_BIN="$NATIVE_ROOT/llvm/bin/llvm-readelf"
SYSROOT="$NATIVE_ROOT/sysroot"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

cat >"$TMP_DIR/ohos_hilog_bridge.c" <<'EOF'
#include <stdarg.h>
#include <stdio.h>
#include <hilog/log.h>

static LogLevel map_prio(int prio) {
  if (prio <= 3) return LOG_DEBUG;
  if (prio == 4) return LOG_INFO;
  if (prio == 5) return LOG_WARN;
  if (prio == 6) return LOG_ERROR;
  return LOG_FATAL;
}

int __android_log_write(int prio, const char *tag, const char *text) {
  const char *t = (tag && tag[0]) ? tag : "TsnetOhos";
  const char *m = text ? text : "";
  return OH_LOG_Print(LOG_APP, map_prio(prio), 0x7500, t, "%{public}s", m);
}

int __android_log_vprint(int prio, const char *tag, const char *fmt, va_list ap) {
  char buf[1024];
  vsnprintf(buf, sizeof(buf), fmt ? fmt : "", ap);
  return __android_log_write(prio, tag, buf);
}
EOF

cd "$GO_DIR"
for abi in $ABIS; do
  case "$abi" in
    arm64-v8a) goarch="arm64"; target="aarch64-linux-ohos" ;;
    x86_64)    goarch="amd64"; target="x86_64-linux-ohos" ;;
    *) echo "ERROR: Unsupported HarmonyOS ABI: $abi" >&2; exit 1 ;;
  esac

  ABI_TMP="$TMP_DIR/$abi"
  mkdir -p "$ABI_TMP"
  "$CLANG_BIN" --target="$target" --sysroot="$SYSROOT" -D__MUSL__ -fPIC -c "$TMP_DIR/ohos_hilog_bridge.c" -o "$ABI_TMP/ohos_hilog_bridge.o"
  "$AR_BIN" rcs "$ABI_TMP/liblog.a" "$ABI_TMP/ohos_hilog_bridge.o"

  WRAPPER="$ABI_TMP/ohos-clang-$abi.sh"
  cat >"$WRAPPER" <<EOF
#!/bin/sh
exec "$CLANG_BIN" --target=$target --sysroot="$SYSROOT" -L"$ABI_TMP" -D__MUSL__ -Wno-unused-command-line-argument "\$@"
EOF
  chmod +x "$WRAPPER"

  OUT_DIR="$LIBS_ROOT/$abi"
  mkdir -p "$OUT_DIR"
  OUT_SO="$OUT_DIR/libtsnet_ohos.so"

  echo "==> Building libtsnet_ohos.so ($target -> $abi)"
  GOOS=android GOARCH="$goarch" CGO_ENABLED=1 CC="$WRAPPER" CGO_LDFLAGS="-fuse-ld=lld -Wl,-soname,libtsnet_ohos.so -lhilog_ndk.z" \
    go build -tags ohos,netgo -buildmode=c-shared -trimpath -ldflags='-s -w' -o "$ABI_TMP/libtsnet_ohos-$abi.so" ./capi

  if [ -x "$READELF_BIN" ]; then
    if "$READELF_BIN" -r "$ABI_TMP/libtsnet_ohos-$abi.so" | grep -E "TLS_TPREL|TPOFF" >/dev/null; then
      echo "ERROR: libtsnet_ohos.so ($abi) contains musl-incompatible initial-exec TLS relocations" >&2
      exit 1
    fi
    if ! "$READELF_BIN" -d "$ABI_TMP/libtsnet_ohos-$abi.so" | grep -F "[libtsnet_ohos.so]" >/dev/null; then
      echo "ERROR: libtsnet_ohos.so ($abi) missing DT_SONAME [libtsnet_ohos.so]" >&2
      exit 1
    fi
  fi

  cp "$ABI_TMP/libtsnet_ohos-$abi.so" "$OUT_SO"
  ls -lh "$OUT_SO"
done
