# Rebuilds and signs catalog/catalog.json, the list of packs the app can
# install from its store.
#
#   make-catalog.ps1                                         uses the library on F:
#   make-catalog.ps1 -Library "E:\Offline Library\OfflineLibrary"
#
# 1. Edit catalog/recipes.json (which packs, where each file downloads from).
# 2. Run this script. It copies titles, versions, sizes and SHA-256 checksums
#    from the checked copy of each pack in -Library, validates the result with
#    the same rules the app uses, signs it with the release key and verifies
#    the signature against the public key compiled into the app.
# 3. Commit catalog/catalog.json and catalog/catalog.json.sig.
#
# Signing uses the private key in %USERPROFILE%\.offline-library\release-signing.key
# (override with -Key), the same key release.ps1 uses. Never commit that key.
param(
  [string]$Library = 'F:\Offline Library\OfflineLibrary',
  [string]$Key = (Join-Path $env:USERPROFILE '.offline-library\release-signing.key')
)
$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$catalogDir = Join-Path $root 'catalog'
$catalog = Join-Path $catalogDir 'catalog.json'
$sig = "$catalog.sig"

if (-not (Test-Path (Join-Path $Library 'library.json'))) { throw "No library.json in $Library. Check the path and that the drive is connected." }
if (-not (Test-Path $Key)) { throw "Signing key not found at $Key" }

$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) { $go = Join-Path $env:LOCALAPPDATA 'Programs\go\bin\go.exe' }

Push-Location (Join-Path $root 'server')
try {
  # The old signature no longer matches once the catalogue is rebuilt.
  Remove-Item $sig -ErrorAction SilentlyContinue

  Write-Host '== Building catalog.json'
  & $go run ./cmd/catalogbuild -library $Library -recipes (Join-Path $catalogDir 'recipes.json') -out $catalog
  if ($LASTEXITCODE) { throw 'building catalog.json failed' }

  Write-Host '== Checking it with the app''s rules'
  & $go test -count=1 -run 'TestCommittedCatalog' .
  if ($LASTEXITCODE) { throw 'catalog.json has problems (see above); fix catalog/recipes.json and run again' }

  Write-Host '== Signing'
  $signer = Join-Path $root 'tools\releasesign.exe'
  & $go build -o $signer ./cmd/releasesign
  if ($LASTEXITCODE) { throw 'building releasesign failed' }
  & $signer sign -key $Key -in $catalog
  if ($LASTEXITCODE) { throw 'signing failed' }
  $embedded = [regex]::Match((Get-Content -Raw (Join-Path $root 'server\releasekey.go')), 'mustPublicKey\("([^"]+)"\)').Groups[1].Value
  & $signer verify -pub $embedded -in $catalog
  if ($LASTEXITCODE) { throw 'catalog.json does not verify against the public key in server/releasekey.go' }

  # Run the check again, now including the signature.
  & $go test -count=1 -run 'TestCommittedCatalog' .
  if ($LASTEXITCODE) { throw 'the signed catalog.json failed the check' }
} finally {
  Pop-Location
}

Write-Host "OK: catalog/catalog.json and catalog.json.sig are ready to commit."
