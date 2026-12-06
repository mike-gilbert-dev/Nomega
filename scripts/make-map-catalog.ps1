# Regenerates catalog/maps.json: the map packs in the store (the world
# overview and the US states), with size estimates from the current
# Protomaps build. Needs the internet. Takes a minute or two.
#
#   make-map-catalog.ps1
#   make-map-catalog.ps1 -Assets "D:\somewhere\assets"   fonts/ and sprites/ to package
#
# It also writes dist\map-assets\nomega-map-assets-v1.zip, the map fonts and
# icons the world pack downloads. That zip is published once as a GitHub
# release (the script prints the command if it isn't there yet); after that
# it only needs re-publishing if the fonts or icons change (bump the version
# in server/maps_catalog_test.go then).
#
# Then run make-catalog.ps1 to merge maps.json into catalog.json and sign it.
param(
  [string]$Assets = ''
)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
$go = (Get-Command go -ErrorAction SilentlyContinue).Source
if (-not $go) { $go = Join-Path $env:LOCALAPPDATA 'Programs\go\bin\go.exe' }

$env:NOMEGA_MAKE_MAP_CATALOG = '1'
if ($Assets) { $env:NOMEGA_MAP_ASSETS = (Resolve-Path $Assets).Path }
Push-Location (Join-Path $root 'server')
try {
  & $go test -count=1 -run 'TestMakeMapCatalog' -v .
  if ($LASTEXITCODE) { throw 'generating catalog/maps.json failed (see above)' }
} finally {
  Pop-Location
  Remove-Item Env:\NOMEGA_MAKE_MAP_CATALOG, Env:\NOMEGA_MAP_ASSETS -ErrorAction SilentlyContinue
}

$zip = Join-Path $root 'dist\map-assets\nomega-map-assets-v1.zip'
$url = 'https://github.com/mike-gilbert-dev/nomega/releases/download/map-assets-v1/nomega-map-assets-v1.zip'
try {
  $published = (Invoke-WebRequest -Method Head -Uri $url -UseBasicParsing -ErrorAction Stop).StatusCode -eq 200
} catch { $published = $false }
Write-Host ''
if ($published) {
  Write-Host 'The map assets release is published. If the fonts or icons changed, see the note at the top of this script.'
} else {
  Write-Host 'Publish the map fonts and icons once (the world map pack downloads them):'
  # --latest=false: the in-app updater asks GitHub for the latest release,
  # which must stay an app version.
  Write-Host "  gh release create map-assets-v1 `"$zip`" --latest=false --title `"Map fonts and icons (v1)`" --notes `"Fonts and icons for Nomega's map packs.`""
}
Write-Host 'Then run scripts\make-catalog.ps1 to rebuild and sign catalog.json.'
