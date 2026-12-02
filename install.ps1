# Universal Windows PowerShell Installer for Tokgon (Windows 10/11 x64 & ARM64)
# Usage:
#   irm https://raw.githubusercontent.com/<owner>/tokgon/main/install.ps1 | iex

$ErrorActionPreference = "Stop"

$Repo = if ($env:TOKGON_REPO) { $env:TOKGON_REPO } else { "truongqv12/tokgon" }
$Version = if ($env:TOKGON_VERSION) { $env:TOKGON_VERSION } else { "latest" }

$Arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
$Asset = "tokgon_windows_$Arch.zip"
$BaseUrl = if ($Version -eq "latest") {
  "https://github.com/$Repo/releases/latest/download"
} else {
  "https://github.com/$Repo/releases/download/$Version"
}

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ("tokgon-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null

try {
  $ZipPath = Join-Path $TmpDir $Asset
  $SumPath = Join-Path $TmpDir "checksums.txt"

  Write-Host "==> Downloading $Asset from $Repo ($Version)..."
  Invoke-WebRequest -Uri "$BaseUrl/$Asset" -OutFile $ZipPath -UseBasicParsing
  Invoke-WebRequest -Uri "$BaseUrl/checksums.txt" -OutFile $SumPath -UseBasicParsing

  $Expected = $null
  foreach ($line in Get-Content $SumPath) {
    $parts = $line.Trim() -split '\s+'
    if ($parts.Count -ge 2 -and ($parts[1].TrimStart('*') -eq $Asset)) {
      $Expected = $parts[0].ToLowerInvariant()
      break
    }
  }
  if (-not $Expected) {
    throw "Asset $Asset not found in checksums.txt"
  }

  $Actual = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLowerInvariant()
  if ($Actual -ne $Expected) {
    throw "SHA-256 mismatch! Expected $Expected, got $Actual"
  }
  Write-Host "==> SHA-256 verified: $Actual"

  $ExtractDir = Join-Path $TmpDir "extracted"
  Expand-Archive -Path $ZipPath -DestinationPath $ExtractDir -Force

  $BinDir = if ($env:TOKGON_BIN_DIR) { $env:TOKGON_BIN_DIR } else { Join-Path $env:LOCALAPPDATA "Tokgon\bin" }
  New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

  $DestExe = Join-Path $BinDir "tokgon.exe"
  if (Test-Path $DestExe) {
    $OldExe = "$DestExe.old"
    Remove-Item -Force -ErrorAction SilentlyContinue $OldExe
    Move-Item -Force $DestExe $OldExe
  }
  Move-Item -Force (Join-Path $ExtractDir "tokgon.exe") $DestExe

  & $DestExe setup --repo $Repo
} finally {
  Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $TmpDir
}
