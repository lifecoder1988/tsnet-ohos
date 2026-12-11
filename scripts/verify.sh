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

echo "==> [1/5] Running Go vet and unit tests"
cd "$GO_DIR"
go vet ./...
go test -v ./...

echo "==> [2/5] Building native HarmonyOS libtsnet_ohos.so (arm64-v8a + x86_64)"
"$SCRIPT_DIR/build-ohos.sh"

echo "==> [3/5] Installing ohpm dependencies and running @tsnet/ohos Hypium unit tests"
cd "$HARMONY_DIR"
ohpm install --all
hvigorw --mode module -p module=library@default -p isOhosTest=false test --no-daemon

REPORT="$HARMONY_DIR/library/.test/default/intermediates/test/coverage_data/test_result.txt"
cat "$REPORT"
grep -q "Failure: 0, Error: 0" "$REPORT"

echo "==> [4/5] Building @tsnet/ohos HAR and Demo HAP"
hvigorw --mode module -p module=library@default -p buildMode=release assembleHar --no-daemon
hvigorw --mode module -p product=default -p buildMode=debug assembleHap --no-daemon

echo "==> [5/5] All tsnet-ohos verification checks passed!"
