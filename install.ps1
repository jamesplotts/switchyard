# Switchyard installer for Windows (PowerShell).
# Downloads the latest release from GitHub and creates Start Menu + Desktop shortcuts.
$ErrorActionPreference = "Stop"

$Repo = if ($env:SWITCHYARD_REPO) { $env:SWITCHYARD_REPO } else { "jamesplotts/switchyard" }
$Arch = if ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture -eq "Arm64") { "arm64" } else { "amd64" }

Write-Host "Fetching latest Switchyard release from github.com/$Repo..."
$Release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "Switchyard-Installer" }
$Tag = $Release.tag_name
$Ver = $Tag.TrimStart("v")
$AssetName = "switchyard-$Ver-windows-$Arch.exe"
$DownloadUrl = "https://github.com/$Repo/releases/download/$Tag/$AssetName"

$InstallDir = Join-Path $env:LOCALAPPDATA "Switchyard"
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$ExePath = Join-Path $InstallDir "Switchyard.exe"

Write-Host "Downloading $AssetName..."
Invoke-WebRequest -Uri $DownloadUrl -OutFile $ExePath

Write-Host "Creating Start Menu and Desktop shortcuts..."
Start-Process -FilePath $ExePath -ArgumentList "--install-app" -Wait

Write-Host ""
Write-Host "Switchyard $Tag installed to $ExePath!" -ForegroundColor Green
Write-Host "Launch it anytime from your Desktop icon or Start Menu."
