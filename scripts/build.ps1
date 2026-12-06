# Builds the UI, cross-compiles the launchers, and assembles dist/drive:
#
#   dist/drive/
#     nomega-windows.exe
#     nomega-linux
#     Nomega.app/            (macOS app: one universal launcher for Apple
#                             Silicon and Intel, with Dock support)
#     Nomega/                (copy of test-drive/Nomega)
#     SHA256SUMS.txt         (checksums of the release files)
#   dist/legacy-mac/         (bare Mac launchers: release assets only, so
#                             drives that still use them can update; the
#                             updater replaces them with Nomega.app)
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
$macDir = Join-Path $root 'dist\legacy-mac'
foreach ($d in $dist, $macDir) {
  if (Test-Path $d) { Remove-Item -Recurse -Force $d }
  New-Item -ItemType Directory -Force $d | Out-Null
}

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
    # Mac launchers go into Nomega.app (below); the bare files are release
    # assets only, kept out of the drive layout.
    $t.path = if ($t.os -eq 'darwin') { Join-Path $macDir $t.name } else { Join-Path $dist $t.name }
    & $go build -trimpath -ldflags "-s -w -X main.version=$Version" -o $t.path .
    if ($LASTEXITCODE) { throw "build failed for $($t.name)" }
  }
} finally {
  Pop-Location
  $env:GOOS = $saved.GOOS; $env:GOARCH = $saved.GOARCH; $env:CGO_ENABLED = $saved.CGO_ENABLED
}

# distpack merges the Mac launchers and writes release zips with Unix
# permissions (server/cmd/distpack). Built for this computer, not a target.
Write-Host '== Building distpack'
$distpack = Join-Path $root 'tools\distpack.exe'
Push-Location (Join-Path $root 'server')
try {
  & $go build -o $distpack ./cmd/distpack
  if ($LASTEXITCODE) { throw 'building distpack failed' }
} finally { Pop-Location }

# Nomega.app: the same launcher for Apple Silicon and Intel in one universal
# binary. Inside an .app it gets a Dock icon (server/appshell_darwin.go) and
# looks for the Nomega folder next to the app. Release builds are signed and
# notarized by scripts/release.ps1; development builds stay unsigned.
Write-Host '== Assembling Nomega.app'
$app = Join-Path $dist 'Nomega.app'
$macos = Join-Path $app 'Contents\MacOS'
$resources = Join-Path $app 'Contents\Resources'
New-Item -ItemType Directory -Force $macos, $resources | Out-Null
& $distpack fat -o (Join-Path $macos 'nomega') (Join-Path $macDir 'nomega-mac-apple-silicon') (Join-Path $macDir 'nomega-mac-intel')
if ($LASTEXITCODE) { throw 'making the universal Mac launcher failed' }
Copy-Item (Join-Path $root 'packaging\macos\Nomega.icns') $resources
$bundleVersion = if ($Version -eq 'dev') { '0.0.0' } else { $Version.TrimStart('v') }
$plist = @"
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleExecutable</key><string>nomega</string>
  <key>CFBundleIdentifier</key><string>io.nomega.Nomega</string>
  <key>CFBundleName</key><string>Nomega</string>
  <key>CFBundleDisplayName</key><string>Nomega</string>
  <key>CFBundleIconFile</key><string>Nomega</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>$bundleVersion</string>
  <key>CFBundleVersion</key><string>$bundleVersion</string>
  <key>LSMinimumSystemVersion</key><string>12.0</string>
  <key>LSApplicationCategoryType</key><string>public.app-category.reference</string>
  <key>NSHighResolutionCapable</key><true/>
</dict>
</plist>
"@
[IO.File]::WriteAllText((Join-Path $app 'Contents\Info.plist'), $plist)  # UTF-8, no BOM

Write-Host '== Writing SHA256SUMS.txt'
# Same format as sha256sum: "<hex>  <name>", LF line endings. Covers the
# launchers on the drive and the bare Mac launchers (release assets);
# release.ps1 adds Nomega.app.zip once the app is signed.
$sums = @(Get-ChildItem $dist -File) + @(Get-ChildItem $macDir -File) | Sort-Object Name | ForEach-Object {
  '{0}  {1}' -f (Get-FileHash -Algorithm SHA256 $_.FullName).Hash.ToLower(), $_.Name
}
[IO.File]::WriteAllText((Join-Path $dist 'SHA256SUMS.txt'), (($sums -join "`n") + "`n"))

if ($Version -ne 'dev') {
  # release.json: what the in-app updater installs. scripts/release.ps1 signs
  # it; the launcher verifies the signature (server/releasekey.go).
  Write-Host '== Writing release.json'
  $files = [ordered]@{}
  # Launchers only (including the bare Mac ones, so drives that still use
  # them can update). Nomega.app is added under "apps" by release.ps1 after
  # it's signed, because signing changes it.
  @(Get-ChildItem $dist -File -Filter 'nomega-*') + @(Get-ChildItem $macDir -File -Filter 'nomega-*') | Sort-Object Name | ForEach-Object {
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
    Copy-Item $t.path $copy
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
