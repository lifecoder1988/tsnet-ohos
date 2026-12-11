#!/bin/sh
set -eu

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
REPO_ROOT="$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)"
GO_DIR="$REPO_ROOT/go"
CAPI_DIR="$GO_DIR/capi"
LOG_BRIDGE_C="$CAPI_DIR/ohos_hilog_bridge.c"
VERSION_SCRIPT="$CAPI_DIR/tsnet_exports.map"
LIBS_ROOT="${1:-$REPO_ROOT/harmony/library/libs}"
ABIS="${OHOS_ABIS:-arm64-v8a x86_64}"

if [ ! -f "$LOG_BRIDGE_C" ] || [ ! -f "$VERSION_SCRIPT" ]; then
  echo "ERROR: Missing CAPI build assets under $CAPI_DIR" >&2
  exit 1
fi

NATIVE_ROOT=""
if [ -n "${OHOS_NATIVE_HOME:-}" ] && [ -x "$OHOS_NATIVE_HOME/llvm/bin/clang" ]; then
  NATIVE_ROOT="$OHOS_NATIVE_HOME"
else
  for candidate in \
    "${DEVECO_SDK_HOME:-}" \
    "${DEVECO_STUDIO_HOME:-}/sdk" \
    "/Applications/DevEco-Studio.app/Contents/sdk" \
    "$HOME/command-line-tools/sdk" \
    "/opt/command-line-tools/sdk" \
    "/opt/deveco-studio/sdk"
  do
    if [ -n "$candidate" ] && [ -x "$candidate/default/openharmony/native/llvm/bin/clang" ]; then
      NATIVE_ROOT="$candidate/default/openharmony/native"
      break
    fi
  done
fi

if [ -z "$NATIVE_ROOT" ]; then
  echo "ERROR: OpenHarmony native NDK not found. Set OHOS_NATIVE_HOME or DEVECO_SDK_HOME." >&2
  exit 1
fi

CLANG_BIN="$NATIVE_ROOT/llvm/bin/clang"
AR_BIN="$NATIVE_ROOT/llvm/bin/llvm-ar"
READELF_BIN="$NATIVE_ROOT/llvm/bin/llvm-readelf"
SYSROOT="$NATIVE_ROOT/sysroot"

for tool in "$CLANG_BIN" "$AR_BIN" "$READELF_BIN"; do
  if [ ! -x "$tool" ]; then
    echo "ERROR: Required NDK tool missing or not executable: $tool" >&2
    exit 1
  fi
done
if [ ! -d "$SYSROOT" ]; then
  echo "ERROR: OpenHarmony sysroot missing: $SYSROOT" >&2
  exit 1
fi
if ! command -v go >/dev/null 2>&1; then
  echo "ERROR: go compiler not found on PATH." >&2
  exit 1
fi

GO_BUILD_TAGS="ohos,netgo,ts_omit_logtail,ts_omit_webclient,ts_omit_ssh,ts_omit_drive,ts_omit_taildrop,ts_omit_serve,ts_omit_aws,ts_omit_bird,ts_omit_kube,ts_omit_dbus,ts_omit_systray,ts_omit_networkmanager,ts_omit_resolved,ts_omit_sdnotify,ts_omit_synology,ts_omit_syslog,ts_omit_tap,ts_omit_tpm,ts_omit_tundevstats,ts_omit_wakeonlan,ts_omit_webbrowser,ts_omit_relayserver,ts_omit_capture,ts_omit_clientupdate,ts_omit_completion,ts_omit_completion_scripts,ts_omit_desktop_sessions,ts_omit_flashappliance,ts_omit_iptables,ts_omit_linuxdnsfight,ts_omit_linkspeed,ts_omit_qrcodes,ts_omit_serviceclientprefs,ts_omit_syspolicy,ts_omit_ace,ts_omit_acme,ts_omit_appconnectors,ts_omit_cloud,ts_omit_doctor,ts_omit_outboundproxy,ts_omit_osrouter,ts_omit_colorable,ts_omit_cliconndiag,ts_omit_debug,ts_omit_debugeventbus,ts_omit_debugportmapper,ts_omit_favorites,ts_omit_hujsonconf,ts_omit_remoteconfig,ts_omit_runtimemetrics,ts_omit_usermetrics,ts_omit_clientmetrics,ts_omit_tailnetlock,ts_omit_unixsocketidentity,ts_omit_advertiseexitnode,ts_omit_advertiseroutes,ts_omit_androidbin,ts_omit_androiddns"

CACHE_BASE="$GO_DIR/.cache/ohos-ndk"
mkdir -p "$CACHE_BASE"

cd "$GO_DIR"
for abi in $ABIS; do
  case "$abi" in
    arm64-v8a) goarch="arm64"; target="aarch64-linux-ohos" ;;
    x86_64)    goarch="amd64"; target="x86_64-linux-ohos" ;;
    *) echo "ERROR: Unsupported HarmonyOS ABI: $abi" >&2; exit 1 ;;
  esac

  ABI_CACHE="$CACHE_BASE/$abi"
  mkdir -p "$ABI_CACHE"
  "$CLANG_BIN" --target="$target" --sysroot="$SYSROOT" -D__MUSL__ -O2 -fPIC -fvisibility=hidden -fstack-protector-strong -D_FORTIFY_SOURCE=2 -c "$LOG_BRIDGE_C" -o "$ABI_CACHE/ohos_hilog_bridge.o"
  "$AR_BIN" rcsD "$ABI_CACHE/liblog.a" "$ABI_CACHE/ohos_hilog_bridge.o"

  WRAPPER="$ABI_CACHE/ohos-clang-$abi.sh"
  {
    printf '%s\n' '#!/bin/sh'
    printf 'exec %s --target=%s --sysroot=%s -L%s -D__MUSL__ -Wno-unused-command-line-argument "$@"\n' \
      "$(printf "'%s'" "$(printf '%s' "$CLANG_BIN" | sed "s/'/'\\\\''/g")")" \
      "$target" \
      "$(printf "'%s'" "$(printf '%s' "$SYSROOT" | sed "s/'/'\\\\''/g")")" \
      "$(printf "'%s'" "$(printf '%s' "$ABI_CACHE" | sed "s/'/'\\\\''/g")")"
  } >"$WRAPPER"
  chmod +x "$WRAPPER"

  OUT_DIR="$LIBS_ROOT/$abi"
  mkdir -p "$OUT_DIR"
  OUT_SO="$OUT_DIR/libtsnet_ohos.so"
  TMP_SO="$ABI_CACHE/libtsnet_ohos-$abi.so"

  echo "==> Building libtsnet_ohos.so ($target -> $abi)"
  GOOS=android GOARCH="$goarch" CGO_ENABLED=1 \
    CC="$WRAPPER" \
    CGO_CFLAGS="-O2 -fstack-protector-strong -D_FORTIFY_SOURCE=2" \
    CGO_LDFLAGS="-fuse-ld=lld -Wl,-soname,libtsnet_ohos.so -Wl,--version-script=$VERSION_SCRIPT -Wl,--as-needed -Wl,-z,relro,-z,now -Wl,-z,noexecstack -lhilog_ndk.z" \
    go build -tags "$GO_BUILD_TAGS" -buildmode=c-shared -trimpath -ldflags='-s -w -buildid=' -o "$TMP_SO" ./capi

  if "$READELF_BIN" -r "$TMP_SO" | grep -E "TLS_TPREL|TPOFF" >/dev/null; then
    echo "ERROR: libtsnet_ohos.so ($abi) contains musl-incompatible initial-exec TLS relocations" >&2
    exit 1
  fi
  if ! "$READELF_BIN" -d "$TMP_SO" | grep -E "SONAME.*\[libtsnet_ohos\.so\]" >/dev/null; then
    echo "ERROR: libtsnet_ohos.so ($abi) missing DT_SONAME [libtsnet_ohos.so]" >&2
    exit 1
  fi

  cp "$TMP_SO" "$OUT_SO"
  ls -lh "$OUT_SO"
done
