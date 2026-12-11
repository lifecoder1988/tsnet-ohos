param(
  [string]$LibsRoot = "",
  [string[]]$Abis = @('arm64-v8a', 'x86_64')
)

$ErrorActionPreference = 'Stop'

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = (Resolve-Path (Join-Path $ScriptDir '..')).Path
$GoDir = Join-Path $RepoRoot 'go'
$CapiDir = Join-Path $GoDir 'capi'
$LogBridgePath = Join-Path $CapiDir 'ohos_hilog_bridge.c'
$VersionScriptPath = Join-Path $CapiDir 'tsnet_exports.map'

if (-not $LibsRoot) {
  $LibsRoot = Join-Path $RepoRoot 'harmony\library\libs'
}

foreach ($Required in @($LogBridgePath, $VersionScriptPath)) {
  if (-not (Test-Path $Required)) {
    Write-Error "Missing required CAPI build asset: $Required"
    exit 1
  }
}

# Locate OpenHarmony native NDK from OHOS_NATIVE_HOME, DevEco Studio, or Command Line Tools.
$NativeRoot = $null
if ($env:OHOS_NATIVE_HOME -and (Test-Path (Join-Path $env:OHOS_NATIVE_HOME 'llvm\bin\clang.exe'))) {
  $NativeRoot = (Resolve-Path $env:OHOS_NATIVE_HOME).Path
}

if (-not $NativeRoot) {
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

  foreach ($SdkRoot in $CandidateSdkRoots) {
    if (-not $SdkRoot -or -not (Test-Path $SdkRoot)) { continue }
    $Probe = Join-Path $SdkRoot 'default\openharmony\native'
    if (Test-Path (Join-Path $Probe 'llvm\bin\clang.exe')) {
      $NativeRoot = (Resolve-Path $Probe).Path
      break
    }
  }
}

if (-not $NativeRoot) {
  Write-Error 'OpenHarmony native NDK (llvm\bin\clang.exe) not found. Set OHOS_NATIVE_HOME or DEVECO_SDK_HOME.'
  exit 1
}

$ClangExe = Join-Path $NativeRoot 'llvm\bin\clang.exe'
$ArExe = Join-Path $NativeRoot 'llvm\bin\llvm-ar.exe'
$ReadElfExe = Join-Path $NativeRoot 'llvm\bin\llvm-readelf.exe'
$Sysroot = Join-Path $NativeRoot 'sysroot'

foreach ($Tool in @($ClangExe, $ArExe, $ReadElfExe, $Sysroot)) {
  if (-not (Test-Path $Tool)) {
    Write-Error "Required OpenHarmony NDK component missing: $Tool"
    exit 1
  }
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

# Stable cache directory preserves Go CGO ActionID cache hits across rebuilds.
$CacheBase = Join-Path $GoDir '.cache\ohos-ndk'
New-Item -ItemType Directory -Force -Path $CacheBase | Out-Null

# HarmonyOS ld-musl rejects initial-exec TLS (R_AARCH64_TLS_TPREL64 / R_X86_64_TPOFF64)
# emitted by Go's GOOS=linux -buildmode=c-shared runtime. Building with GOOS=android
# avoids initial-exec TLS relocations while -tags netgo avoids bionic getnameinfo.
# Tailscale ts_omit_* tags disable logtail uploads (privacy) and strip desktop/server bloat.
$GoBuildTags = @(
  'ohos', 'netgo',
  'ts_omit_logtail', 'ts_omit_webclient', 'ts_omit_ssh', 'ts_omit_drive',
  'ts_omit_taildrop', 'ts_omit_serve', 'ts_omit_aws', 'ts_omit_bird',
  'ts_omit_kube', 'ts_omit_dbus', 'ts_omit_systray', 'ts_omit_networkmanager',
  'ts_omit_resolved', 'ts_omit_sdnotify', 'ts_omit_synology', 'ts_omit_syslog',
  'ts_omit_tap', 'ts_omit_tpm', 'ts_omit_tundevstats', 'ts_omit_wakeonlan',
  'ts_omit_webbrowser', 'ts_omit_relayserver', 'ts_omit_capture',
  'ts_omit_clientupdate', 'ts_omit_completion', 'ts_omit_completion_scripts',
  'ts_omit_desktop_sessions', 'ts_omit_flashappliance', 'ts_omit_iptables',
  'ts_omit_linuxdnsfight', 'ts_omit_linkspeed', 'ts_omit_qrcodes',
  'ts_omit_serviceclientprefs', 'ts_omit_syspolicy', 'ts_omit_ace',
  'ts_omit_acme', 'ts_omit_appconnectors', 'ts_omit_cloud', 'ts_omit_doctor',
  'ts_omit_outboundproxy', 'ts_omit_osrouter', 'ts_omit_colorable',
  'ts_omit_cliconndiag', 'ts_omit_debug', 'ts_omit_debugeventbus',
  'ts_omit_debugportmapper', 'ts_omit_favorites', 'ts_omit_hujsonconf',
  'ts_omit_remoteconfig', 'ts_omit_runtimemetrics', 'ts_omit_usermetrics',
  'ts_omit_clientmetrics', 'ts_omit_tailnetlock', 'ts_omit_unixsocketidentity',
  'ts_omit_advertiseexitnode', 'ts_omit_advertiseroutes',
  'ts_omit_androidbin', 'ts_omit_androiddns'
) -join ','

# Save caller environment variables so interactive PowerShell sessions remain clean.
$SavedEnv = @{
  GOOS        = $env:GOOS
  GOARCH      = $env:GOARCH
  CGO_ENABLED = $env:CGO_ENABLED
  CC          = $env:CC
  CGO_CFLAGS  = $env:CGO_CFLAGS
  CGO_LDFLAGS = $env:CGO_LDFLAGS
}

$PrevLocation = Get-Location
try {
  Set-Location $GoDir
  $VersionScriptArg = $VersionScriptPath -replace '\\', '/'

  foreach ($Abi in $Abis) {
    if (-not $AbiTable.ContainsKey($Abi)) {
      Write-Error "Unsupported HarmonyOS ABI: $Abi (expected arm64-v8a or x86_64)"
      exit 1
    }
    $Spec = $AbiTable[$Abi]
    $OutDir = Join-Path $LibsRoot $Abi
    New-Item -ItemType Directory -Force -Path $OutDir | Out-Null
    $OutSo = Join-Path $OutDir 'libtsnet_ohos.so'

    $AbiCacheDir = Join-Path $CacheBase $Abi
    New-Item -ItemType Directory -Force -Path $AbiCacheDir | Out-Null

    $BridgeObj = Join-Path $AbiCacheDir 'ohos_hilog_bridge.o'
    $LibLogA = Join-Path $AbiCacheDir 'liblog.a'
    & $ClangExe --target=$($Spec.Target) --sysroot="$Sysroot" -D__MUSL__ -O2 -fPIC -fvisibility=hidden -fstack-protector-strong -D_FORTIFY_SOURCE=2 -c $LogBridgePath -o $BridgeObj
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    & $ArExe rcsD $LibLogA $BridgeObj
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    # cgo requires an absolute CC path and splits on spaces; write a cached .cmd shim
    # and convert to an 8.3 short path if the repo path itself contains spaces.
    $WrapperAbs = Join-Path $AbiCacheDir ("ohos-clang-" + $Abi + ".cmd")
    $WrapperBody = "@echo off`r`n`"$ClangExe`" --target=$($Spec.Target) --sysroot=`"$Sysroot`" -L`"$AbiCacheDir`" -D__MUSL__ -Wno-unused-command-line-argument %*`r`n"
    if (-not (Test-Path $WrapperAbs) -or ((Get-Content -Raw -Encoding ASCII $WrapperAbs) -ne $WrapperBody)) {
      [System.IO.File]::WriteAllText($WrapperAbs, $WrapperBody, [System.Text.Encoding]::ASCII)
    }
    $CcPath = $WrapperAbs
    if ($CcPath -match '\s') {
      $Fso = New-Object -ComObject Scripting.FileSystemObject
      $CcPath = $Fso.GetFile($WrapperAbs).ShortPath
    }

    $TmpSo = Join-Path $AbiCacheDir ("libtsnet_ohos-" + $Abi + ".so")
    Write-Host "==> Building libtsnet_ohos.so ($($Spec.Target) -> $Abi)"
    $env:GOOS = 'android'
    $env:GOARCH = $Spec.GoArch
    $env:CGO_ENABLED = '1'
    $env:CC = $CcPath
    $env:CGO_CFLAGS = '-O2 -fstack-protector-strong -D_FORTIFY_SOURCE=2'
    $env:CGO_LDFLAGS = "-fuse-ld=lld -Wl,-soname,libtsnet_ohos.so -Wl,--version-script=$VersionScriptArg -Wl,--as-needed -Wl,-z,relro,-z,now -Wl,-z,noexecstack -lhilog_ndk.z"

    & $GoCmd build -tags $GoBuildTags -buildmode=c-shared -trimpath -ldflags='-s -w -buildid=' -o $TmpSo ./capi
    if ($LASTEXITCODE -ne 0) {
      exit $LASTEXITCODE
    }

    # Mandatory ELF gate: zero initial-exec TLS relocations and exact DT_SONAME.
    $TlsRelocs = & $ReadElfExe -r $TmpSo | Select-String -Pattern 'TLS_TPREL|TPOFF'
    if ($TlsRelocs) {
      Write-Error "libtsnet_ohos.so ($Abi) contains HarmonyOS-incompatible initial-exec TLS relocations:`n$TlsRelocs"
      exit 1
    }
    $Soname = (& $ReadElfExe -d $TmpSo | Select-String 'SONAME') -join "`n"
    if ($Soname -notmatch 'SONAME.*\[libtsnet_ohos\.so\]') {
      Write-Error "libtsnet_ohos.so ($Abi) missing expected DT_SONAME [libtsnet_ohos.so]. Got:`n$Soname"
      exit 1
    }

    Copy-Item -Force $TmpSo $OutSo
    $Info = Get-Item $OutSo
    Write-Host ("==> Built {0} ({1:N2} MB)" -f $Info.FullName, ($Info.Length / 1MB))
  }
} finally {
  Set-Location $PrevLocation
  foreach ($Key in $SavedEnv.Keys) {
    if ($null -eq $SavedEnv[$Key]) {
      Remove-Item -Path ("Env:" + $Key) -ErrorAction SilentlyContinue
    } else {
      Set-Item -Path ("Env:" + $Key) -Value $SavedEnv[$Key]
    }
  }
}
