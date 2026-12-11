<#
.SYNOPSIS
  Zero-UAC per-user installer/uninstaller for TailAssist on Windows.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\Install-TailAssist.ps1
  powershell -ExecutionPolicy Bypass -File .\Install-TailAssist.ps1 -Uninstall
#>
param(
  [switch]$Uninstall,
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "TailAssist")
)

$ErrorActionPreference = "Stop"
$StartMenuDir = Join-Path ([Environment]::GetFolderPath("Programs")) "TailAssist"
$DesktopShortcut = Join-Path ([Environment]::GetFolderPath("Desktop")) "TailAssist.lnk"

if ($Uninstall) {
  if (Test-Path $DesktopShortcut) { Remove-Item -Force $DesktopShortcut }
  if (Test-Path $StartMenuDir) { Remove-Item -Recurse -Force $StartMenuDir }
  if (Test-Path $InstallDir) { Remove-Item -Recurse -Force $InstallDir }
  Write-Host "TailAssist removed from $InstallDir."
  exit 0
}

$SourceDir = Split-Path -Parent $MyInvocation.MyCommand.Path
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $StartMenuDir | Out-Null

$Files = @(
  "tailassist-desktop.exe",
  "tailassist-agent.exe",
  "tailassist-updater.exe",
  "tailassist-windows-service.exe",
  "tailassist-win-capture.exe",
  "Install-RemoteUnlock.ps1",
  "Install-VirtualDisplay.ps1",
  "tailassist-desktop.exe.manifest",
  "ffmpeg.exe",
  "tailassist.ico",
  "LICENSE",
  "README.md"
)
foreach ($File in $Files) {
  $Src = Join-Path $SourceDir $File
  if (Test-Path $Src) {
    Copy-Item -Force $Src (Join-Path $InstallDir $File)
  }
}

$Shell = New-Object -ComObject WScript.Shell
foreach ($LinkPath in @((Join-Path $StartMenuDir "TailAssist.lnk"), $DesktopShortcut)) {
  $Shortcut = $Shell.CreateShortcut($LinkPath)
  $Shortcut.TargetPath = Join-Path $InstallDir "tailassist-desktop.exe"
  $Shortcut.WorkingDirectory = $InstallDir
  $Shortcut.IconLocation = Join-Path $InstallDir "tailassist.ico"
  $Shortcut.Description = "TailAssist Serverless Remote Desktop & Meet"
  $Shortcut.Save()
}

Write-Host "TailAssist installed to $InstallDir. Launch from the Start Menu or Desktop shortcut."
