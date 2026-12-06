# Builds, signs and (with -Publish) publishes a release.
#
#   release.ps1 -Version v0.2.1 -Notes notes.md            build + sign + zip only (check the output)
#   release.ps1 -Version v0.2.1 -Notes notes.md -Publish   also tag, push and create the GitHub release
#   release.ps1 ... -NoMacSign                             skip signing Nomega.app (test builds only; not with -Publish)
#
# Nomega.app is signed with the Developer ID certificate, notarized by Apple
# and stapled (scripts/sign-mac.ps1, credentials in
# %USERPROFILE%\.offline-library\apple\). Notarizing can take a while.
#
# Signing uses the private key in %USERPROFILE%\.offline-library\release-signing.key
# (override with -Key). That key must never be committed or uploaded.
param(
  [Parameter(Mandatory)] [string]$Version,
  [Parameter(Mandatory)] [string]$Notes,
  [string]$Key = (Join-Path $env:USERPROFILE '.offline-library\release-signing.key'),
  [switch]$Publish,
  [switch]$NoMacSign
)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
if ($Version -notmatch '^v\d+\.\d+\.\d+$') { throw "Version must look like v1.2.3 (got '$Version')" }
if (-not (Test-Path $Notes)) { throw "Release notes file not found: $Notes" }
if (-not (Test-Path $Key)) { throw "Signing key not found at $Key" }
if ($Publish -and $NoMacSign) { throw 'Published releases must have a signed Nomega.app; drop -NoMacSign.' }
$Notes = (Resolve-Path $Notes).Path

if ($Publish) {
  Push-Location $root
  try {
    if (git status --porcelain) { throw 'Commit or stash your changes first: a release must match a commit.' }
    if ((git rev-parse --abbrev-ref HEAD) -ne 'main') { throw 'Releases are made from main.' }
    if (git tag --list $Version) { throw "Tag $Version already exists." }
  } finally { Pop-Location }
}

# 1. Build all launchers with the version embedded (also writes release.json).
& (Join-Path $PSScriptRoot 'build.ps1') -Version $Version
$dist = Join-Path $root 'dist\drive'

# 2. Sign, notarize and staple Nomega.app.
$app = Join-Path $dist 'Nomega.app'
if ($NoMacSign) {
  Write-Host '== Skipping macOS signing (-NoMacSign): Nomega.app is unsigned'
} else {
  & (Join-Path $PSScriptRoot 'sign-mac.ps1') -Path $app -Notarize
}

# 3. Zip the signed app for the in-app updater (distpack keeps the Unix
#    permissions the app needs) and list it in release.json and
#    SHA256SUMS.txt. release.json is signed after this, so it covers the app.
$distpack = Join-Path $root 'tools\distpack.exe'
$appZip = Join-Path $root 'dist\Nomega.app.zip'
Remove-Item $appZip -ErrorAction SilentlyContinue
& $distpack zip -o $appZip $app
if ($LASTEXITCODE) { throw 'zipping Nomega.app failed' }
$appHash = (Get-FileHash -Algorithm SHA256 $appZip).Hash.ToLower()
$manifestPath = Join-Path $dist 'release.json'
$manifest = Get-Content -Raw $manifestPath | ConvertFrom-Json
$apps = [ordered]@{ 'Nomega.app' = [ordered]@{ asset = 'Nomega.app.zip'; sha256 = $appHash; size = (Get-Item $appZip).Length } }
$manifest | Add-Member -NotePropertyName apps -NotePropertyValue $apps -Force
[IO.File]::WriteAllText($manifestPath, ($manifest | ConvertTo-Json -Depth 5 -Compress) + "`n")  # UTF-8, no BOM
[IO.File]::AppendAllText((Join-Path $dist 'SHA256SUMS.txt'), "$appHash  Nomega.app.zip`n")

# 4. Sign release.json, then verify it against the public key compiled into
#    the launcher, so a wrong or mismatched key can never be shipped.
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) { $go = Join-Path $env:LOCALAPPDATA 'Programs\go\bin\go.exe' }
$signer = Join-Path $root 'tools\releasesign.exe'
Push-Location (Join-Path $root 'server')
try {
  & $go build -o $signer ./cmd/releasesign
  if ($LASTEXITCODE) { throw 'building releasesign failed' }
} finally { Pop-Location }

Write-Host '== Signing release.json'
& $signer sign -key $Key -in (Join-Path $dist 'release.json')
if ($LASTEXITCODE) { throw 'signing failed' }
$embedded = [regex]::Match((Get-Content -Raw (Join-Path $root 'server\releasekey.go')), 'mustPublicKey\("([^"]+)"\)').Groups[1].Value
& $signer verify -pub $embedded -in (Join-Path $dist 'release.json')
if ($LASTEXITCODE) { throw 'release.json does not verify against the public key in server/releasekey.go' }

# 5. Zip for new drives: the Windows and Linux launchers, Nomega.app and the
#    checksums (no bare Mac launchers). distpack keeps Unix permissions;
#    Compress-Archive drops them, and then Macs refuse to open Nomega.app.
$launchers = Get-ChildItem $dist -File -Filter 'nomega-*'
$zip = Join-Path $root "dist\nomega-$Version.zip"
Remove-Item $zip -ErrorAction SilentlyContinue
& $distpack zip -o $zip @($launchers.FullName) $app (Join-Path $dist 'SHA256SUMS.txt')
if ($LASTEXITCODE) { throw 'zipping the release failed' }

# Release assets: the zip; each launcher and Nomega.app.zip (the updater
# downloads these by name); the bare Mac launchers, so drives that still use
# them can update (dist\legacy-mac); checksums and the signed manifest; and
# the launchers under their pre-rename names for drives on v0.3.0 and
# earlier (dist\legacy, see build.ps1).
$assets = @($zip) + @($launchers | ForEach-Object FullName) + @($appZip) +
  @(Get-ChildItem (Join-Path $root 'dist\legacy-mac') -File | ForEach-Object FullName) +
  @('SHA256SUMS.txt', 'release.json', 'release.json.sig' | ForEach-Object { Join-Path $dist $_ }) +
  @(Get-ChildItem (Join-Path $root 'dist\legacy') -File | ForEach-Object FullName)
Write-Host ''
Write-Host "Release $Version is ready:"
$assets | ForEach-Object { '  {0,-45} {1,8:N1} MB' -f (Split-Path $_ -Leaf), ((Get-Item $_).Length / 1MB) }

if (-not $Publish) {
  Write-Host ''
  Write-Host 'Not published (run again with -Publish to tag, push and create the GitHub release).'
  return
}

# 6. Tag, push and publish.
Push-Location $root
try {
  git tag -a $Version -m "Nomega $Version"
  git push origin main
  git push origin $Version
  gh release create $Version --title "Nomega $Version" --notes-file $Notes @assets
  if ($LASTEXITCODE) { throw 'gh release create failed' }
} finally { Pop-Location }
