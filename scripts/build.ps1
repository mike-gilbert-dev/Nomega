# Builds the UI, cross-compiles the launchers, and assembles dist/drive:
#
#   dist/drive/
#     nomega-windows.exe
#     nomega-mac-apple-silicon
#     nomega-mac-intel
#     nomega-linux
#     Start Nomega.command   (double-click helper for macOS)
#     Nomega/                (copy of test-drive/Nomega)
#     SHA256SUMS.txt         (checksums of the launchers, for releases/updates)
#
# Copy the contents of dist/drive to the root of the external drive
# (only the nomega-* files when updating a drive that already has packs).
#
#   build.ps1                    development build, reports version "dev"
#   build.ps1 -Version v0.2.0    release build
param([string]$Version = 'dev')
$ErrorActionPreference = 'Stop'
if ($Version -ne 'dev' -and $Version -notmatch '^v\d+\.\d+\.\d+$') { throw "Version must look like v1.2.3 (got '$Version')" }
$root = Split-Path $PSScriptRoot -Parent

$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) { $go = Join-Path $env:LOCALAPPDATA 'Programs\go\bin\go.exe' }
if (-not (Test-Path $go)) { throw 'Go not found. Install Go or add it to PATH.' }

Write-Host '== Generating test library'
node (Join-Path $root 'scripts\make-test-drive.mjs')
if ($LASTEXITCODE) { throw 'make-test-drive failed' }

Write-Host '== Building UI'
Push-Location (Join-Path $root 'web')
try {
  if (-not (Test-Path node_modules)) { npm install; if ($LASTEXITCODE) { throw 'npm install failed' } }
  npm run check
  if ($LASTEXITCODE) { throw 'UI type check failed' }
  npm run build
  if ($LASTEXITCODE) { throw 'UI build failed' }
} finally { Pop-Location }
New-Item -ItemType File -Force (Join-Path $root 'server\webdist\.gitkeep') | Out-Null

$dist = Join-Path $root 'dist\drive'
if (Test-Path $dist) { Remove-Item -Recurse -Force $dist }
New-Item -ItemType Directory -Force $dist | Out-Null

$targets = @(
  @{ os = 'windows'; arch = 'amd64'; name = 'nomega-windows.exe';       legacy = 'start-windows.exe' },
  @{ os = 'darwin';  arch = 'arm64'; name = 'nomega-mac-apple-silicon'; legacy = 'start-mac-apple-silicon' },
  @{ os = 'darwin';  arch = 'amd64'; name = 'nomega-mac-intel';         legacy = 'start-mac-intel' },
  @{ os = 'linux';   arch = 'amd64'; name = 'nomega-linux';             legacy = 'start-linux' }
)

$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
Push-Location (Join-Path $root 'server')
try {
  foreach ($t in $targets) {
    Write-Host "== Building $($t.name)"
    $env:GOOS = $t.os; $env:GOARCH = $t.arch; $env:CGO_ENABLED = '0'
    & $go build -trimpath -ldflags "-s -w -X main.version=$Version" -o (Join-Path $dist $t.name) .
    if ($LASTEXITCODE) { throw "build failed for $($t.name)" }
  }
} finally {
  Pop-Location
  $env:GOOS = $saved.GOOS; $env:GOARCH = $saved.GOARCH; $env:CGO_ENABLED = $saved.CGO_ENABLED
}

Write-Host '== Copying helper launchers'
Copy-Item (Join-Path $root 'launchers\*') $dist

Write-Host '== Writing SHA256SUMS.txt'
# Same format as sha256sum: "<hex>  <name>", LF line endings.
$sums = Get-ChildItem $dist -File | Sort-Object Name | ForEach-Object {
  '{0}  {1}' -f (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLower(), $_.Name
}
[IO.File]::WriteAllText((Join-Path $dist 'SHA256SUMS.txt'), (($sums -join "`n") + "`n"))

if ($Version -ne 'dev') {
  # release.json: what the in-app updater installs. scripts/release.ps1 signs
  # it; the launcher verifies the signature (server/releasekey.go).
  Write-Host '== Writing release.json'
  $files = [ordered]@{}
  # Launchers only: the .command helper ships in the zip (GitHub renames
  # asset names containing spaces, so the updater couldn't fetch it by name).
  Get-ChildItem $dist -File -Filter 'nomega-*' | Sort-Object Name | ForEach-Object {
    $files[$_.Name] = [ordered]@{ sha256 = (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLower(); size = $_.Length }
  }

  # Transition from the old launcher names (v0.3.0 and earlier were start-*).
  # An old launcher only updates if its own name is in release.json, so
  # releases also carry the same programs under the old names, in
  # dist\legacy (release assets only, not part of the drive layout).
  # Drop this once old drives have been updated.
  $legacyDir = Join-Path $root 'dist\legacy'
  if (Test-Path $legacyDir) { Remove-Item -Recurse -Force $legacyDir }
  New-Item -ItemType Directory -Force $legacyDir | Out-Null
  foreach ($t in $targets) {
    $copy = Join-Path $legacyDir $t.legacy
    Copy-Item (Join-Path $dist $t.name) $copy
    $files[$t.legacy] = [ordered]@{ sha256 = (Get-FileHash -Algorithm SHA256 $copy).Hash.ToLower(); size = (Get-Item $copy).Length }
  }
  $manifest = [ordered]@{ schema = 1; version = $Version; files = $files } | ConvertTo-Json -Depth 4 -Compress
  [IO.File]::WriteAllText((Join-Path $dist 'release.json'), $manifest + "`n")  # UTF-8, no BOM
}

Write-Host '== Copying test library'
Copy-Item -Recurse (Join-Path $root 'test-drive\Nomega') (Join-Path $dist 'Nomega')

Write-Host ''
Write-Host "Done ($Version). Drive layout is in $dist"
Get-ChildItem $dist | Format-Table Name, @{ n = 'Size'; e = { if ($_.PSIsContainer) { '<dir>' } else { '{0:N1} MB' -f ($_.Length / 1MB) } } } -AutoSize
