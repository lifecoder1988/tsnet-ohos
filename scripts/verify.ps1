$ErrorActionPreference = 'Stop'

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = (Resolve-Path (Join-Path $ScriptDir '..')).Path
$GoDir = Join-Path $RepoRoot 'go'
$HarmonyDir = Join-Path $RepoRoot 'harmony'

function Add-PathIfExists([string]$Dir) {
  if ($Dir -and (Test-Path $Dir)) {
    $env:PATH = "$Dir;$env:PATH"
  }
}

$CandidateRoots = @(
  $env:DEVECO_STUDIO_HOME,
  'C:\Program Files\Huawei\DevEco Studio',
  'D:\Program Files\Huawei\DevEco Studio',
  'C:\Huawei\DevEco Studio',
  'D:\Huawei\DevEco Studio',
  'C:\DevEco Studio',
  'D:\DevEco Studio',
  'C:\command-line-tools',
  'D:\command-line-tools'
)
if ($env:LOCALAPPDATA) {
  $CandidateRoots += (Join-Path $env:LOCALAPPDATA 'Huawei\DevEco Studio')
}
if ($env:USERPROFILE) {
  $CandidateRoots += (Join-Path $env:USERPROFILE 'command-line-tools')
}

foreach ($Root in $CandidateRoots) {
  if (-not $Root -or -not (Test-Path $Root)) { continue }
  if (-not $env:DEVECO_SDK_HOME -and (Test-Path (Join-Path $Root 'sdk'))) {
    $env:DEVECO_SDK_HOME = Join-Path $Root 'sdk'
  }
  Add-PathIfExists (Join-Path $Root 'tools\hvigor\bin')
  Add-PathIfExists (Join-Path $Root 'tools\ohpm\bin')
  Add-PathIfExists (Join-Path $Root 'tools\node')
  Add-PathIfExists (Join-Path $Root 'bin')
  Add-PathIfExists (Join-Path $Root 'ohpm\bin')
  Add-PathIfExists (Join-Path $Root 'hvigor\bin')
  Add-PathIfExists (Join-Path $Root 'tool\node')
}

$OhpmCmd = (Get-Command ohpm.bat, ohpm -ErrorAction SilentlyContinue | Select-Object -First 1).Source
$HvigorCmd = (Get-Command hvigorw.bat, hvigorw -ErrorAction SilentlyContinue | Select-Object -First 1).Source

Write-Host '==> [1/5] Running Go vet and unit tests'
Set-Location $GoDir
& go vet ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& go test -v -count=1 ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host '==> [2/5] Building native HarmonyOS libtsnet_ohos.so (arm64-v8a + x86_64)'
& (Join-Path $ScriptDir 'build-ohos.ps1')
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

if (-not $OhpmCmd -or -not $HvigorCmd) {
  Write-Error 'ohpm or hvigorw not found. Install DevEco Studio or Command Line Tools.'
  exit 1
}

Set-Location $HarmonyDir
Write-Host '==> [3/5] Installing ohpm dependencies and running @tsnet/ohos Hypium unit tests'
& $OhpmCmd install --all
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

& $HvigorCmd --mode module -p 'module=library@default' -p isOhosTest=false test --no-daemon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$ReportPath = Join-Path $HarmonyDir 'library\.test\default\intermediates\test\coverage_data\test_result.txt'
if (-not (Test-Path $ReportPath)) {
  Write-Error "Missing Hypium test report at $ReportPath"
  exit 1
}
$ReportText = Get-Content -Raw -Encoding UTF8 $ReportPath
Write-Host $ReportText
if ($ReportText -notmatch 'Failure:\s*0,\s*Error:\s*0' -or $ReportText -match 'Tests run:\s*0\b') {
  Write-Error 'Hypium tests failed in @tsnet/ohos library'
  exit 1
}

# Remove transient Hypium .test cache before assembling Release HAR so test artifacts are not bundled.
Remove-Item -Recurse -Force -ErrorAction SilentlyContinue (Join-Path $HarmonyDir 'library\.test')

Write-Host '==> [4/5] Building @tsnet/ohos Release HAR and Demo Debug HAP'
& $HvigorCmd --mode module -p 'module=library@default' -p buildMode=release assembleHar --no-daemon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

& $HvigorCmd --mode module -p product=default -p buildMode=debug assembleHap --no-daemon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host '==> [5/5] Verifying ELF hardening, RUNPATH, C11 runtime, and Release HAR public API'
$ReadElf = if ($env:OHOS_NATIVE_HOME) {
  Join-Path $env:OHOS_NATIVE_HOME 'llvm\bin\llvm-readelf.exe'
} elseif ($env:DEVECO_SDK_HOME) {
  Join-Path $env:DEVECO_SDK_HOME 'default\openharmony\native\llvm\bin\llvm-readelf.exe'
} else { '' }

if (-not $ReadElf -or -not (Test-Path $ReadElf)) {
  Write-Error "llvm-readelf.exe not found at $ReadElf"
  exit 1
}

$BuiltNapiSo = Join-Path $HarmonyDir 'library\build\default\intermediates\libs\default\arm64-v8a\libtsnet_ohos_napi.so'
if (-not (Test-Path $BuiltNapiSo)) {
  Write-Error "Missing built N-API library at $BuiltNapiSo"
  exit 1
}

$DynInfo = (& $ReadElf -d $BuiltNapiSo) -join "`n"
if ($DynInfo -notmatch 'NEEDED.*\[libace_napi\.z\.so\]') {
  Write-Error "libtsnet_ohos_napi.so must declare DT_NEEDED [libace_napi.z.so]. Got:`n$DynInfo"
  exit 1
}
if ($DynInfo -match 'NEEDED.*\[libtsnet_ohos\.so\]') {
  Write-Error "libtsnet_ohos_napi.so must lazy-dlopen libtsnet_ohos.so (no eager DT_NEEDED). Got:`n$DynInfo"
  exit 1
}
if ($DynInfo -match 'libc\+\+_shared\.so') {
  Write-Error "libtsnet_ohos_napi.so must be pure C11 and not depend on libc++_shared.so. Got:`n$DynInfo"
  exit 1
}
if ($DynInfo -match 'RUNPATH.*([A-Za-z]:/|/Users/|/home/)') {
  Write-Error "libtsnet_ohos_napi.so leaks host build path in DT_RUNPATH:`n$DynInfo"
  exit 1
}
$NapiTls = & $ReadElf -r $BuiltNapiSo | Select-String -Pattern 'TLS_TPREL|TPOFF'
if ($NapiTls) {
  Write-Error "libtsnet_ohos_napi.so contains musl-incompatible TLS relocations:`n$NapiTls"
  exit 1
}

$GoSo = Join-Path $HarmonyDir 'library\libs\arm64-v8a\libtsnet_ohos.so'
$GoSyms = (& $ReadElf --dyn-syms $GoSo) -join "`n"
foreach ($ExportSym in @('tsnet_start', 'tsnet_fetch', 'tsnet_open_forward', 'tsnet_close_forward', 'tsnet_set_event_callback', 'tsnet_free_string')) {
  if ($GoSyms -notmatch "\b$ExportSym\b") {
    Write-Error "libtsnet_ohos.so missing required exported C-ABI symbol $ExportSym"
    exit 1
  }
}

# Inspect Release HAR artifact to guarantee unmangled public API and clean ABI layout.
$HarPath = Join-Path $HarmonyDir 'library\build\default\outputs\default\library.har'
if (-not (Test-Path $HarPath)) {
  Write-Error "Missing Release HAR at $HarPath"
  exit 1
}
$HarList = & tar -tzf $HarPath
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if ($HarList -match 'x86_64/libtsnet_ohos\.so') {
  Write-Error 'Release HAR unexpectedly contains unpaired x86_64/libtsnet_ohos.so'
  exit 1
}
if ($HarList -match 'libc\+\+_shared\.so') {
  Write-Error 'Release HAR unexpectedly bundles libc++_shared.so'
  exit 1
}
if ($HarList -match '^package/\.test/') {
  Write-Error 'Release HAR unexpectedly bundles transient Hypium .test artifacts'
  exit 1
}
if (-not ($HarList -match 'arm64-v8a/libtsnet_ohos\.so') -or -not ($HarList -match 'arm64-v8a/libtsnet_ohos_napi\.so')) {
  Write-Error 'Release HAR missing required arm64-v8a native libraries'
  exit 1
}

$TmpHarDir = Join-Path ([System.IO.Path]::GetTempPath()) ("tsnet-har-check-" + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Force -Path $TmpHarDir | Out-Null
try {
  & tar -xzf $HarPath -C $TmpHarDir
  $IndexFile = Join-Path $TmpHarDir 'package\Index.d.ets'
  if (-not (Test-Path $IndexFile)) {
    $IndexFile = Join-Path $TmpHarDir 'package\Index.ets'
  }
  if (-not (Test-Path $IndexFile)) {
    Write-Error 'Release HAR missing package/Index.ets (and package/Index.d.ets)'
    exit 1
  }
  $IndexText = Get-Content -Raw -Encoding UTF8 $IndexFile
  foreach ($Sym in @('TsnetClient', 'HarmonyAppProxy', 'HarmonyHuksKeyStore', 'NativeTsnetBridge', 'TsnetError', 'TsnetErrorCode')) {
    if ($IndexText -notmatch "\b$Sym\b") {
      Write-Error "Release HAR index is missing public symbol $Sym (obfuscation regression?)"
      exit 1
    }
  }
  if (-not (Test-Path (Join-Path $TmpHarDir 'package\THIRD_PARTY_LICENSES.md'))) {
    Write-Error 'Release HAR missing package/THIRD_PARTY_LICENSES.md'
    exit 1
  }
} finally {
  Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $TmpHarDir
}

$HarInfo = Get-Item $HarPath
Write-Host ("==> Release HAR verified: {0} ({1:N2} MB)" -f $HarInfo.FullName, ($HarInfo.Length / 1MB))
Write-Host '==> All tsnet-ohos verification checks passed!'
