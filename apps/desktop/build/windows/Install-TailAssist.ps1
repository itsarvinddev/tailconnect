<#
.SYNOPSIS
  Zero-UAC per-user installer/uninstaller for TailAssist on Windows.
.EXAMPLE
  powershell -ExecutionPolicy Bypass -File .\Install-TailAssist.ps1
  powershell -ExecutionPolicy Bypass -File .\Install-TailAssist.ps1 -ConfigureFirewall
  powershell -ExecutionPolicy Bypass -File .\Install-TailAssist.ps1 -Uninstall
#>
param(
  [switch]$Uninstall,
  [switch]$ConfigureFirewall,
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "TailAssist")
)

$ErrorActionPreference = "Stop"
$StartMenuDir = Join-Path ([Environment]::GetFolderPath("Programs")) "TailAssist"
$DesktopShortcut = Join-Path ([Environment]::GetFolderPath("Desktop")) "TailAssist.lnk"
$FirewallRuleName = "TailAssist Direct Network & WebRTC"
$IsAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole(
  [Security.Principal.WindowsBuiltInRole]::Administrator
)

if ($Uninstall) {
  if ($IsAdmin) {
    Remove-NetFirewallRule -DisplayName $FirewallRuleName -ErrorAction SilentlyContinue
  }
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

$DesktopExe = Join-Path $InstallDir "tailassist-desktop.exe"
if ($IsAdmin -or $ConfigureFirewall) {
  if (-not $IsAdmin) {
    Write-Warning "Skipping Windows Defender Firewall rule setup: run Install-TailAssist.ps1 -ConfigureFirewall from an elevated (Administrator) PowerShell to allow inbound Direct Network (:7444) and WebRTC UDP."
  } else {
    # Remove any auto-generated Windows Firewall Block rules for this binary before adding the Allow rule.
    Get-NetFirewallApplicationFilter -Program $DesktopExe -ErrorAction SilentlyContinue | ForEach-Object {
      $rule = Get-NetFirewallRule -AssociatedNetFirewallApplicationFilter $_ -ErrorAction SilentlyContinue
      if ($rule -and $rule.Action -eq "Block") {
        Remove-NetFirewallRule -Name $rule.Name -ErrorAction SilentlyContinue
      }
    }
    Remove-NetFirewallRule -DisplayName $FirewallRuleName -ErrorAction SilentlyContinue
    New-NetFirewallRule -DisplayName $FirewallRuleName -Direction Inbound -Action Allow -Program $DesktopExe -Profile Private,Domain | Out-Null
    Write-Host "Configured Windows Defender Firewall allow rule ($FirewallRuleName) for $DesktopExe."
  }
}

Write-Host "TailAssist installed to $InstallDir. Launch from the Start Menu or Desktop shortcut."
