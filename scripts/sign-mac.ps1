# Signs, notarizes and staples macOS builds with rcodesign (runs on Windows,
# no Mac needed). Uses the Developer ID certificate and App Store Connect API
# key in %USERPROFILE%\.offline-library\apple\ (see docs: Apple Signing Setup).
# Those files must never be committed or uploaded.
#
#   sign-mac.ps1 -Setup                         download rcodesign, prepare key files (once)
#   sign-mac.ps1 -Test                          copy dist\drive\Nomega.app (from build.ps1) to dist\mac-test, sign + notarize + staple it
#   sign-mac.ps1 -Path X.app                    sign only
#   sign-mac.ps1 -Path X.app -Notarize          sign, notarize, staple
param(
  [switch]$Setup,
  [switch]$Test,
  [string]$Path,
  [switch]$Notarize,
  [string]$AppleDir = (Join-Path $env:USERPROFILE '.offline-library\apple')
)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent

# Pinned rcodesign release (github.com/indygreg/apple-platform-rs).
$rcVersion = '0.29.0'
$rcZipName = "apple-codesign-$rcVersion-x86_64-pc-windows-msvc"
$rcSha256  = '54bb500e2da7a8de02fcae0f331d1cac6e6d7173b4281042ff9c528ba3159aaa'
$rcDir     = Join-Path $root "tools\rcodesign-$rcVersion"
$rc        = Join-Path $rcDir 'rcodesign.exe'

# Apple credentials.
$issuerId  = 'bbd36bfe-43c0-47d1-a723-5349fb1fd213'
$keyId     = 'W9428548L9'
$p8        = Join-Path $AppleDir "AuthKey_$keyId.p8"
$apiJson   = Join-Path $AppleDir 'app-store-connect-key.json'
$certDer   = Join-Path $AppleDir 'developerID_application.cer'
$certPem   = Join-Path $AppleDir 'developer-id-cert.pem'
$keyPem    = Join-Path $AppleDir 'developer-id.key'


function Install-Rcodesign {
  if (Test-Path $rc) { return }
  Write-Host "== Downloading rcodesign $rcVersion"
  $zip = Join-Path $env:TEMP "$rcZipName.zip"
  $url = "https://github.com/indygreg/apple-platform-rs/releases/download/apple-codesign%2F$rcVersion/$rcZipName.zip"
  Invoke-WebRequest -Uri $url -OutFile $zip -UseBasicParsing
  $hash = (Get-FileHash -Algorithm SHA256 $zip).Hash.ToLower()
  if ($hash -ne $rcSha256) { Remove-Item $zip; throw "rcodesign download checksum mismatch ($hash)" }
  $tmp = Join-Path $env:TEMP "rcodesign-extract-$rcVersion"
  if (Test-Path $tmp) { Remove-Item -Recurse -Force $tmp }
  Expand-Archive $zip $tmp
  New-Item -ItemType Directory -Force $rcDir | Out-Null
  Copy-Item (Join-Path $tmp "$rcZipName\*") $rcDir
  Remove-Item -Recurse -Force $tmp, $zip
}

function Initialize-Keys {
  foreach ($f in $p8, $certDer, $keyPem) {
    if (-not (Test-Path $f)) { throw "Missing $f (see docs: Apple Signing Setup)" }
  }
  # Apple's .cer is DER; rcodesign takes PEM.
  if (-not (Test-Path $certPem)) {
    Write-Host '== Converting certificate to PEM'
    $b64 = [Convert]::ToBase64String([IO.File]::ReadAllBytes($certDer), 'InsertLineBreaks')
    [IO.File]::WriteAllText($certPem, "-----BEGIN CERTIFICATE-----`n$($b64 -replace "`r", '')`n-----END CERTIFICATE-----`n")
  }
  if (-not (Test-Path $apiJson)) {
    Write-Host '== Writing App Store Connect API key JSON'
    & $rc encode-app-store-connect-api-key --output-path $apiJson $issuerId $keyId $p8
    if ($LASTEXITCODE) { throw 'encode-app-store-connect-api-key failed' }
  }
}

function Get-PemFlag {
  # Newer rcodesign calls it --pem-source; older versions --pem-file.
  if ((& $rc sign --help) -match '--pem-source') { '--pem-source' } else { '--pem-file' }
}

function Invoke-Sign([string]$target) {
  Write-Host "== Signing $target"
  $pem = Get-PemFlag
  & $rc sign $pem $keyPem $pem $certPem --code-signature-flags runtime $target
  if ($LASTEXITCODE) { throw "signing failed: $target" }
  # rcodesign verify only takes Mach-O files, so for a bundle check its main
  # executable (named by CFBundleExecutable in Info.plist).
  $check = $target
  if (Test-Path $target -PathType Container) {
    $plist = Get-Content -Raw (Join-Path $target 'Contents\Info.plist')
    $exe = [regex]::Match($plist, '<key>CFBundleExecutable</key>\s*<string>([^<]+)</string>').Groups[1].Value
    if (-not $exe) { throw "CFBundleExecutable not found in $target\Contents\Info.plist" }
    $check = Join-Path $target "Contents\MacOS\$exe"
  }
  & $rc verify $check
  if ($LASTEXITCODE) { throw "signature does not verify: $check" }
}

function Invoke-Notarize([string]$target) {
  Write-Host "== Notarizing $target (usually a few minutes)"
  # Apple can take well over 10 minutes (rcodesign's default wait), especially
  # for a team's first submissions, so wait up to an hour when supported.
  $wait = @()
  if ((& $rc notary-submit --help) -match '--max-wait-seconds') { $wait = @('--max-wait-seconds', '3600') }
  & $rc notary-submit --api-key-file $apiJson --staple @wait $target
  if ($LASTEXITCODE) { throw "notarization failed: $target (see the submission log above, or: rcodesign notary-log)" }
}

function New-TestApp {
  $built = Join-Path $root 'dist\drive\Nomega.app'
  if (-not (Test-Path $built)) { throw "Build first: $built not found (scripts\build.ps1)" }
  $testDir = Join-Path $root 'dist\mac-test'
  if (Test-Path $testDir) { Remove-Item -Recurse -Force $testDir }
  New-Item -ItemType Directory -Force $testDir | Out-Null
  Copy-Item -Recurse $built $testDir
  Join-Path $testDir 'Nomega.app'
}

Install-Rcodesign
Initialize-Keys
if ($Setup) { Write-Host "Ready. rcodesign: $rc"; return }

if ($Test) {
  $app = New-TestApp
  Invoke-Sign $app
  Invoke-Notarize $app
  Write-Host ''
  Write-Host "Test passed: $app is signed, notarized and stapled."
  Write-Host 'Copy it to a Mac to double-check: spctl -a -vvv -t exec Nomega.app'
  return
}

if (-not $Path) { throw 'Give -Setup, -Test, or -Path <file or .app>' }
Invoke-Sign $Path
if ($Notarize) { Invoke-Notarize $Path }
