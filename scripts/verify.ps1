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
& go test -v ./...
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

Write-Host '==> [4/5] Building @tsnet/ohos HAR and Demo HAP (debug & release)'
& $HvigorCmd --mode module -p 'module=library@default' -p buildMode=release assembleHar --no-daemon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

& $HvigorCmd --mode module -p product=default -p buildMode=debug assembleHap --no-daemon
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

Write-Host '==> [5/5] Verifying ELF DT_NEEDED and TLS relocations'
$ReadElf = if ($env:DEVECO_SDK_HOME) { Join-Path $env:DEVECO_SDK_HOME 'default\openharmony\native\llvm\bin\llvm-readelf.exe' } else { '' }
$BuiltNapiSo = Join-Path $HarmonyDir 'library\build\default\intermediates\libs\default\arm64-v8a\libtsnet_ohos_napi.so'
if ($ReadElf -and (Test-Path $ReadElf) -and (Test-Path $BuiltNapiSo)) {
  $Needed = (& $ReadElf -d $BuiltNapiSo | Select-String 'NEEDED') -join "`n"
  if ($Needed -notmatch '\[libtsnet_ohos\.so\]') {
    Write-Error "libtsnet_ohos_napi.so must declare DT_NEEDED [libtsnet_ohos.so]. Got:`n$Needed"
    exit 1
  }
}

Write-Host '==> All tsnet-ohos verification checks passed!'
