param(
  [string]$LibsRoot = "",
  [string[]]$Abis = @('arm64-v8a', 'x86_64')
)

$ErrorActionPreference = 'Stop'

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = (Resolve-Path (Join-Path $ScriptDir '..')).Path
$GoDir = Join-Path $RepoRoot 'go'

if (-not $LibsRoot) {
  $LibsRoot = Join-Path $RepoRoot 'harmony\library\libs'
}

# Locate OpenHarmony native NDK from DevEco Studio or Command Line Tools.
$CandidateSdkRoots = @(
  $env:DEVECO_SDK_HOME,
  'C:\Program Files\Huawei\DevEco Studio\sdk',
  'D:\Program Files\Huawei\DevEco Studio\sdk',
  'C:\Huawei\DevEco Studio\sdk',
  'D:\Huawei\DevEco Studio\sdk',
  'C:\DevEco Studio\sdk',
  'D:\DevEco Studio\sdk',
  'C:\command-line-tools\sdk',
  'D:\command-line-tools\sdk'
)
if ($env:DEVECO_STUDIO_HOME) {
  $CandidateSdkRoots = @((Join-Path $env:DEVECO_STUDIO_HOME 'sdk')) + $CandidateSdkRoots
}
if ($env:LOCALAPPDATA) {
  $CandidateSdkRoots += (Join-Path $env:LOCALAPPDATA 'Huawei\DevEco Studio\sdk')
}
if ($env:USERPROFILE) {
  $CandidateSdkRoots += (Join-Path $env:USERPROFILE 'command-line-tools\sdk')
}

$NativeRoot = $null
foreach ($SdkRoot in $CandidateSdkRoots) {
  if (-not $SdkRoot -or -not (Test-Path $SdkRoot)) { continue }
  $Probe = Join-Path $SdkRoot 'default\openharmony\native'
  if (Test-Path (Join-Path $Probe 'llvm\bin\clang.exe')) {
    $NativeRoot = (Resolve-Path $Probe).Path
    break
  }
}

if (-not $NativeRoot) {
  Write-Error 'OpenHarmony native NDK (default\openharmony\native\llvm\bin\clang.exe) not found. Set DEVECO_SDK_HOME or install DevEco Studio.'
  exit 1
}

$ClangExe = Join-Path $NativeRoot 'llvm\bin\clang.exe'
$ArExe = Join-Path $NativeRoot 'llvm\bin\llvm-ar.exe'
$ReadElfExe = Join-Path $NativeRoot 'llvm\bin\llvm-readelf.exe'
$Sysroot = Join-Path $NativeRoot 'sysroot'
if (-not (Test-Path $Sysroot)) {
  Write-Error "OpenHarmony sysroot missing at $Sysroot"
  exit 1
}
if (-not (Test-Path $ArExe)) {
  Write-Error "OpenHarmony llvm-ar missing at $ArExe"
  exit 1
}

$GoCmd = (Get-Command go -ErrorAction SilentlyContinue | Select-Object -First 1).Source
if (-not $GoCmd) {
  Write-Error 'go compiler not found on PATH.'
  exit 1
}

$AbiTable = @{
  'arm64-v8a' = @{ GoArch = 'arm64'; Target = 'aarch64-linux-ohos' }
  'x86_64'    = @{ GoArch = 'amd64'; Target = 'x86_64-linux-ohos' }
}

$TmpBuildDir = Join-Path ([System.IO.Path]::GetTempPath()) ("tsnet-ohos-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $TmpBuildDir | Out-Null

# HarmonyOS ld-musl rejects initial-exec TLS (R_AARCH64_TLS_TPREL64 / R_X86_64_TPOFF64)
# emitted by Go's GOOS=linux -buildmode=c-shared runtime. Building with GOOS=android
# avoids initial-exec TLS relocations while -tags netgo uses HarmonyOS's /etc/resolv.conf
# without relying on Android bionic's non-standard getnameinfo prototype.
# Bridge Go's Android runtime log symbols directly to HarmonyOS HiLog (libhilog_ndk.z.so).
$LogBridgeC = @'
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
'@
$LogBridgePath = Join-Path $TmpBuildDir 'ohos_hilog_bridge.c'
[System.IO.File]::WriteAllText($LogBridgePath, $LogBridgeC, [System.Text.Encoding]::ASCII)

$PrevLocation = Get-Location
try {
  Set-Location $GoDir
  foreach ($Abi in $Abis) {
    if (-not $AbiTable.ContainsKey($Abi)) {
      Write-Error "Unsupported HarmonyOS ABI: $Abi (expected arm64-v8a or x86_64)"
      exit 1
    }
    $Spec = $AbiTable[$Abi]
    $OutDir = Join-Path $LibsRoot $Abi
    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    $OutSo = Join-Path $OutDir 'libtsnet_ohos.so'

    $AbiTmpDir = Join-Path $TmpBuildDir $Abi
    New-Item -ItemType Directory -Force -Path $AbiTmpDir | Out-Null

    $BridgeObj = Join-Path $AbiTmpDir 'ohos_hilog_bridge.o'
    $LibLogA = Join-Path $AbiTmpDir 'liblog.a'
    & $ClangExe --target=$($Spec.Target) --sysroot="$Sysroot" -D__MUSL__ -fPIC -c $LogBridgePath -o $BridgeObj
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    & $ArExe rcs $LibLogA $BridgeObj
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    # cgo splits CC on spaces; wrap clang.exe in a space-free .cmd shim per target ABI.
    $WrapperCmd = Join-Path $AbiTmpDir ("ohos-clang-" + $Abi + ".cmd")
    $WrapperBody = "@echo off`r`n`"$ClangExe`" --target=$($Spec.Target) --sysroot=`"$Sysroot`" -L`"$AbiTmpDir`" -D__MUSL__ -Wno-unused-command-line-argument %*`r`n"
    [System.IO.File]::WriteAllText($WrapperCmd, $WrapperBody, [System.Text.Encoding]::ASCII)

    $TmpSo = Join-Path $AbiTmpDir ("libtsnet_ohos-" + $Abi + ".so")
    Write-Host "==> Building libtsnet_ohos.so ($($Spec.Target) -> $Abi)"
    $env:GOOS = 'android'
    $env:GOARCH = $Spec.GoArch
    $env:CGO_ENABLED = '1'
    $env:CC = $WrapperCmd
    $env:CGO_LDFLAGS = '-fuse-ld=lld -Wl,-soname,libtsnet_ohos.so -lhilog_ndk.z'

    & $GoCmd build -tags ohos,netgo -buildmode=c-shared -trimpath -ldflags='-s -w' -o $TmpSo ./capi
    if ($LASTEXITCODE -ne 0) {
      exit $LASTEXITCODE
    }

    if (Test-Path $ReadElfExe) {
      $TlsRelocs = & $ReadElfExe -r $TmpSo | Select-String -Pattern 'TLS_TPREL|TPOFF'
      if ($TlsRelocs) {
        Write-Error "libtsnet_ohos.so ($Abi) contains HarmonyOS-incompatible initial-exec TLS relocations:`n$TlsRelocs"
        exit 1
      }
      $Soname = (& $ReadElfExe -d $TmpSo | Select-String 'SONAME') -join "`n"
      if ($Soname -notmatch '\[libtsnet_ohos\.so\]') {
        Write-Error "libtsnet_ohos.so ($Abi) missing expected DT_SONAME [libtsnet_ohos.so]. Got:`n$Soname"
        exit 1
      }
    }

    Copy-Item -Force $TmpSo $OutSo
    $Info = Get-Item $OutSo
    Write-Host ("==> Built {0} ({1:N2} MB)" -f $Info.FullName, ($Info.Length / 1MB))
  }
} finally {
  Set-Location $PrevLocation
  Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $TmpBuildDir
}
