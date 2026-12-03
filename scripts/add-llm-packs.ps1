# Adds the local-LLM packs to a library: the llama.cpp runtime for Windows
# (Vulkan build) and a Gemma 4 model. Needs internet.
#
#   add-llm-packs.ps1 -Library "F:\Offline Library\OfflineLibrary"                     small model (3.1 GB)
#   add-llm-packs.ps1 -Library "F:\Offline Library\OfflineLibrary" -Model gemma-4-26b  large model (17 GB)
#
# Run it once per model; Chat picks the largest installed model that fits the
# computer, so keep the small one as the fallback for less capable machines.
#
# Downloads are pinned and checked against published SHA-256 checksums; a
# mismatch stops the script before anything is added. library.json is backed
# up before it is changed, and packs are added only if missing. The runtime
# is left alone when the same build is already installed and complete.
# Safe to re-run: finished downloads are reused and resumed if interrupted.
#
# Downloads go to -StagingDir (default: a folder in %TEMP% on the local disk)
# and are checked there before being copied to the library in one pass. Long
# downloads written straight to a USB drive can make it drop out, and a failed
# copy is easy to retry without downloading again.
param(
  [Parameter(Mandatory)] [string]$Library,
  [ValidateSet('gemma-4-e2b', 'gemma-4-26b')] [string]$Model = 'gemma-4-e2b',
  [string]$StagingDir = (Join-Path $env:TEMP 'olib-llm')
)
$ErrorActionPreference = 'Stop'

# ---- Pinned downloads (update deliberately, together with the checksums) ----
# Requirements are listed best first; GB values are compared after rounding
# the computer's memory to whole GB (server/hwprobe.go).
$models = @{
  'gemma-4-e2b' = @{
    Id            = 'gemma-4-e2b'
    File          = 'gemma-4-E2B-it-Q4_K_M.gguf'
    Repo          = 'unsloth/gemma-4-E2B-it-GGUF'
    Size          = 3106738272
    Sha256        = '740185b21d22ceb83a11c3aa62ad5842ef32c70f6096d756bbee85a1e4ec34b8'
    Version       = 'Q4_K_M'
    Title         = 'Gemma 4 E2B (small chat model)'
    Description   = 'Small local language model for Chat. Runs on most computers, with or without a graphics card.'
    ContextTokens = 8192
    Requirements  = @(
      [ordered]@{ mode = 'gpu'; minVramGB = 4 },
      [ordered]@{ mode = 'cpu'; minRamGB = 8 }
    )
  }
  'gemma-4-26b' = @{
    Id            = 'gemma-4-26b'
    File          = 'gemma-4-26B-A4B-it-UD-Q4_K_XL.gguf'
    Repo          = 'unsloth/gemma-4-26B-A4B-it-GGUF'
    Size          = 17010980576
    Sha256        = 'ef728c8e0c337fd1067b947af006e38a9ef2419e56feced4fd29b4bf0636e30c'
    Version       = 'UD-Q4_K_XL'
    Title         = 'Gemma 4 26B (large chat model)'
    Description   = 'Larger, more accurate local language model for Chat. Best with a graphics card that has 20 GB of memory; also runs, more slowly, with 32 GB of system memory.'
    ContextTokens = 16384
    # 17 GB of weights plus room for the conversation. With less graphics
    # memory, llama.cpp keeps part of the model in system memory (split).
    Requirements  = @(
      [ordered]@{ mode = 'gpu'; minVramGB = 20 },
      [ordered]@{ mode = 'split'; minVramGB = 8; minRamGB = 32 },
      [ordered]@{ mode = 'cpu'; minRamGB = 32 }
    )
  }
}
$llm = $models[$Model]
$llm.Url = "https://huggingface.co/$($llm.Repo)/resolve/main/$($llm.File)"
$runtime = @{
  Id     = 'llm-runtime'
  Build  = 'b11785'
  File   = 'llama-b11785-bin-win-vulkan-x64.zip'
  Url    = 'https://github.com/ggml-org/llama.cpp/releases/download/b11785/llama-b11785-bin-win-vulkan-x64.zip'
  Size   = 36804732
  Sha256 = '77445cf9d79347a23cf78775d513913798bd173a1168de192a41454dc8e10e67'
}

$libraryJson = Join-Path $Library 'library.json'
if (-not (Test-Path $libraryJson)) { throw "No library.json in $Library. Check the path and that the drive is connected." }
# Absolute path: the .NET file calls below don't follow PowerShell's current folder.
$Library = (Resolve-Path $Library).ProviderPath
$libraryJson = Join-Path $Library 'library.json'
$utf8 = New-Object System.Text.UTF8Encoding($false)   # no BOM: the Go server's JSON parser rejects one

function Get-Sha256([string]$Path) { (Get-FileHash $Path -Algorithm SHA256).Hash.ToLower() }

function Assert-Download([hashtable]$Item, [string]$Path) {
  $len = (Get-Item $Path).Length
  if ($len -ne $Item.Size) { throw "$($Item.File) is $len bytes, expected $($Item.Size). Delete it and run again." }
  Write-Host "Checking SHA-256 of $($Item.File) ..."
  $actual = Get-Sha256 $Path
  if ($actual -ne $Item.Sha256) { throw "Checksum mismatch for $($Item.File) (expected $($Item.Sha256), got $actual). Delete it and run again." }
}

function Write-JsonFile([string]$Path, $Value) {
  $tmp = "$Path.tmp"
  [IO.File]::WriteAllText($tmp, ($Value | ConvertTo-Json -Depth 10), $utf8)
  Move-Item -Force $tmp $Path
}

# ---- Model pack ----
$modelDir  = Join-Path $Library "packs\$($llm.Id)"
$modelDest = Join-Path $modelDir "content\$($llm.File)"
$modelStaged = Join-Path $StagingDir $llm.File
if (-not (Test-Path $modelDest)) {
  if (-not (Test-Path $modelStaged)) {
    Write-Host ("Downloading {0} ({1:N1} GB) to {2} ..." -f $llm.File, ($llm.Size / 1GB), $StagingDir)
    & (Join-Path $PSScriptRoot 'download-resumable.ps1') -Url $llm.Url -Dest $modelStaged
  }
  Assert-Download $llm $modelStaged
  Write-Host "Copying $($llm.File) to the library ..."
  New-Item -ItemType Directory -Force (Split-Path $modelDest) | Out-Null
  Copy-Item -Force $modelStaged "$modelDest.copying"
  Move-Item -Force "$modelDest.copying" $modelDest
}
Assert-Download $llm $modelDest   # re-checks the copy on the library drive
Remove-Item "$modelDest.part" -ErrorAction SilentlyContinue   # left by older direct downloads
Remove-Item $modelStaged -ErrorAction SilentlyContinue

Write-JsonFile (Join-Path $modelDir 'pack.json') ([ordered]@{
  schemaVersion = 1
  packId        = $llm.Id
  title         = $llm.Title
  description   = $llm.Description
  category      = 'ai'
  format        = 'llm'
  version       = $llm.Version
  languages     = @('en')
  contentDate   = '2026'
  entrypoint    = "content/$($llm.File)"
  files         = @([ordered]@{ path = "content/$($llm.File)"; sizeBytes = $llm.Size; sha256 = $llm.Sha256 })
  source        = [ordered]@{
    name        = 'Google Gemma 4 (GGUF by Unsloth)'
    url         = "https://huggingface.co/$($llm.Repo)"
    license     = 'Apache-2.0'
    attribution = 'Gemma 4 by Google DeepMind; quantized by Unsloth.'
  }
  viewer        = [ordered]@{
    family        = 'gemma-4'
    contextTokens = $llm.ContextTokens
    requirements  = $llm.Requirements
  }
})
Write-Host "OK: model pack $($llm.Id)"

# ---- Runtime pack ----
$runtimeDir = Join-Path $Library "packs\$($runtime.Id)"
$platformDir = Join-Path $runtimeDir 'content\windows-x64'

# Already installed: the same build with every file present at its size. (The
# app checks their SHA-256 itself before each start.)
function Test-RuntimeInstalled {
  $manifest = Join-Path $runtimeDir 'pack.json'
  if (-not (Test-Path $manifest)) { return $false }
  $existing = Get-Content -Raw -Encoding UTF8 $manifest | ConvertFrom-Json
  if ($existing.version -ne $runtime.Build -or -not $existing.files) { return $false }
  foreach ($f in $existing.files) {
    $p = Join-Path $runtimeDir ($f.path -replace '/', '\')
    if (-not (Test-Path $p) -or (Get-Item $p).Length -ne $f.sizeBytes) { return $false }
  }
  return $true
}

if (Test-RuntimeInstalled) {
  Write-Host "OK: runtime pack $($runtime.Id) $($runtime.Build) is already installed"
} else {
New-Item -ItemType Directory -Force $StagingDir | Out-Null
$zip = Join-Path $StagingDir $runtime.File
if (-not (Test-Path $zip) -or (Get-Item $zip).Length -ne $runtime.Size) {
  Write-Host "Downloading $($runtime.File) ..."
  curl.exe -L -sS --fail -o $zip $runtime.Url
  if ($LASTEXITCODE) { Remove-Item $zip -ErrorAction SilentlyContinue; throw 'download failed' }
}
Assert-Download $runtime $zip

$unpacked = Join-Path $StagingDir "unpacked-$($runtime.Build)"
if (Test-Path $unpacked) { Remove-Item -Recurse -Force $unpacked }
Expand-Archive -Path $zip -DestinationPath $unpacked
$server = Get-ChildItem $unpacked -Recurse -Filter 'llama-server.exe' | Select-Object -First 1
if (-not $server) { throw "llama-server.exe was not found in $($runtime.File)." }

# Keep only what llama-server needs: the program, its DLLs and the licence.
if (Test-Path $platformDir) { Remove-Item -Recurse -Force $platformDir }
New-Item -ItemType Directory -Force $platformDir | Out-Null
Get-ChildItem $server.DirectoryName -File |
  Where-Object { $_.Name -eq 'llama-server.exe' -or $_.Extension -eq '.dll' -or $_.Name -like 'LICENSE*' } |
  Copy-Item -Destination $platformDir
Remove-Item -Recurse -Force $unpacked
if (-not (Get-ChildItem $platformDir -Filter 'LICENSE*')) {
  Write-Warning "No licence file was found in $($runtime.File). llama.cpp is MIT-licensed; add its LICENSE to $platformDir before sharing this library."
}

$files = @(Get-ChildItem $platformDir -File | Sort-Object Name | ForEach-Object {
  [ordered]@{ path = "content/windows-x64/$($_.Name)"; sizeBytes = $_.Length; sha256 = (Get-Sha256 $_.FullName) }
})
Write-JsonFile (Join-Path $runtimeDir 'pack.json') ([ordered]@{
  schemaVersion = 1
  packId        = $runtime.Id
  title         = 'Chat runtime (llama.cpp)'
  description   = 'Runs the local chat models. Windows build for now.'
  category      = 'ai'
  format        = 'llm-runtime'
  version       = $runtime.Build
  languages     = @()
  contentDate   = '2026'
  entrypoint    = 'content/windows-x64/llama-server.exe'
  files         = $files
  source        = [ordered]@{
    name        = 'llama.cpp'
    url         = "https://github.com/ggml-org/llama.cpp/releases/tag/$($runtime.Build)"
    license     = 'MIT'
    attribution = 'llama.cpp by the ggml authors.'
  }
  viewer        = [ordered]@{ platforms = [ordered]@{ 'windows-x64' = 'content/windows-x64/llama-server.exe' } }
})
Write-Host "OK: runtime pack $($runtime.Id) ($($files.Count) files)"
}

# ---- library.json ----
$lib = Get-Content -Raw -Encoding UTF8 $libraryJson | ConvertFrom-Json
$wanted = @("packs/$($runtime.Id)/pack.json", "packs/$($llm.Id)/pack.json")
$missing = @($wanted | Where-Object { $lib.packs -notcontains $_ })
if ($missing.Count) {
  $backup = "$libraryJson.bak-$(Get-Date -Format yyyyMMdd-HHmmss)"
  Copy-Item $libraryJson $backup
  $lib.packs = @($lib.packs) + $missing
  Write-JsonFile $libraryJson $lib
  Write-Host "Added to library.json: $($missing -join ', ') (backup: $backup)"
} else {
  Write-Host 'library.json already lists these packs.'
}
Write-Host 'Done. Test with: cd server; go run . -dev -library "<this library folder>"'
