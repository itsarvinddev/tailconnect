param(
  [switch]$Uninstall,
  [switch]$ConfigureFirewall,
  [switch]$NoUsageStatistics,
  [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "TailAssist")
)

$ErrorActionPreference = "Stop"
$AppName = "TailConnect"
$Programs = [Environment]::GetFolderPath("Programs")
$Desktop = [Environment]::GetFolderPath("Desktop")
$StartMenuDir = Join-Path $Programs $AppName
$DesktopExe = Join-Path $InstallDir "tailassist-desktop.exe"
$Shell = New-Object -ComObject WScript.Shell
$FirewallRuleName = "TailConnect Direct Network & WebRTC"
$LegacyFirewallRuleName = "TailAssist Direct Network & WebRTC"
$PublicFirewallRuleName = "TailConnect on public networks (local network and Tailscale)"
$IsAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole(
  [Security.Principal.WindowsBuiltInRole]::Administrator
)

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

function Remove-AppShortcuts([string]$Name) {
  $MenuDir = Join-Path $Programs $Name
  foreach ($Dir in @($MenuDir, $Desktop)) {
    $Link = Join-Path $Dir "$Name.lnk"
    if (!(Test-Path -LiteralPath $Link -PathType Leaf)) { continue }
    try {
      if ($Shell.CreateShortcut($Link).TargetPath -eq $DesktopExe) {
        Remove-Item -LiteralPath $Link -Force
      }
    } catch {
      Write-Warning "Could not check or remove $Link. Leaving it in place."
    }
  }
  if ((Test-Path -LiteralPath $MenuDir -PathType Container) -and !(Get-ChildItem -LiteralPath $MenuDir -Force)) {
    [IO.Directory]::Delete($MenuDir)
  }
}

if ($Uninstall) {
  if ($IsAdmin) {
    Remove-NetFirewallRule -DisplayName $FirewallRuleName, $LegacyFirewallRuleName, $PublicFirewallRuleName -ErrorAction SilentlyContinue
  }
  Remove-AppShortcuts $AppName
  Remove-AppShortcuts "TailAssist"
  if (Test-Path -LiteralPath $DesktopExe -PathType Leaf) {
    foreach ($File in $Files) {
      $Path = Join-Path $InstallDir $File
      if (Test-Path -LiteralPath $Path -PathType Leaf) { Remove-Item -LiteralPath $Path -Force }
    }
    if (!(Get-ChildItem -LiteralPath $InstallDir -Force)) { [IO.Directory]::Delete($InstallDir) }
  }
  Write-Host "TailConnect removed from $InstallDir."
  exit 0
}

$SourceDir = Split-Path -Parent $MyInvocation.MyCommand.Path
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
New-Item -ItemType Directory -Force -Path $StartMenuDir | Out-Null

foreach ($File in $Files) {
  $Src = Join-Path $SourceDir $File
  if (Test-Path $Src) {
    Copy-Item -Force $Src (Join-Path $InstallDir $File)
  }
}

$CreatedShortcuts = $true
foreach ($Dir in @($StartMenuDir, $Desktop)) {
  $LinkPath = Join-Path $Dir "$AppName.lnk"
  $Shortcut = $Shell.CreateShortcut($LinkPath)
  if ((Test-Path -LiteralPath $LinkPath) -and $Shortcut.TargetPath -ne $DesktopExe) {
    Write-Warning "Leaving an existing shortcut for a different app at $LinkPath."
    $CreatedShortcuts = $false
    continue
  }
  $Shortcut.TargetPath = $DesktopExe
  $Shortcut.WorkingDirectory = $InstallDir
  $Shortcut.IconLocation = Join-Path $InstallDir "tailassist.ico"
  $Shortcut.Description = "TailConnect Serverless Remote Desktop & Meet"
  $Shortcut.Save()
}
if ($CreatedShortcuts) { Remove-AppShortcuts "TailAssist" }

if ($IsAdmin -or $ConfigureFirewall) {
  if (-not $IsAdmin) {
    Write-Warning "Skipping Windows Defender Firewall rule setup: run Install-TailAssist.ps1 -ConfigureFirewall from an elevated (Administrator) PowerShell to allow inbound Direct Network (:7444) and WebRTC UDP."
  } else {
    # Windows Firewall auto-generated Block rules override Allow rules, so remove any existing Block rules for this binary first.
    Get-NetFirewallApplicationFilter -Program $DesktopExe -ErrorAction SilentlyContinue | ForEach-Object {
      $rule = Get-NetFirewallRule -AssociatedNetFirewallApplicationFilter $_ -ErrorAction SilentlyContinue
      if ($rule -and $rule.Action -eq "Block") {
        Remove-NetFirewallRule -Name $rule.Name -ErrorAction SilentlyContinue
      }
    }
    Remove-NetFirewallRule -DisplayName $FirewallRuleName, $LegacyFirewallRuleName, $PublicFirewallRuleName -ErrorAction SilentlyContinue
    New-NetFirewallRule -DisplayName $FirewallRuleName -Direction Inbound -Action Allow -Program $DesktopExe -Profile Private,Domain | Out-Null
    # Windows treats unknown Wi-Fi as Public, so allow only nearby and Tailscale addresses there.
    New-NetFirewallRule -DisplayName $PublicFirewallRuleName -Direction Inbound -Action Allow -Program $DesktopExe -Profile Public -RemoteAddress LocalSubnet,100.64.0.0/10,fd7a:115c:a1e0::/48 | Out-Null
    Write-Host "Configured Windows Defender Firewall allow rule ($FirewallRuleName) for $DesktopExe."
  }
}

if ($NoUsageStatistics) {
  $StatsDir = Join-Path $env:APPDATA "tailconnect"
  $LegacyStatsDir = Join-Path $env:APPDATA "tailassist"
  if (-not (Test-Path -LiteralPath (Join-Path $StatsDir "telemetry.json")) -and (Test-Path -LiteralPath $LegacyStatsDir)) {
    $StatsDir = $LegacyStatsDir
  }
  New-Item -ItemType Directory -Force -Path $StatsDir | Out-Null
  Set-Content -LiteralPath (Join-Path $StatsDir "telemetry-choice") -Value "off" -Encoding ASCII
  Write-Host "Anonymous usage statistics are turned off."
} else {
  Write-Host "TailConnect sends anonymous usage statistics: a daily report, a summary when a meeting you host ends, and crash reports. They contain no names, addresses, screen content, audio, chat or files."
  Write-Host "Turn them off in the app under Settings, People and privacy, or run Install-TailAssist.ps1 -NoUsageStatistics. Details: https://tailconnect.com/docs/reference/privacy"
}

Write-Host "TailConnect installed to $InstallDir. Launch from the Start Menu or Desktop shortcut."
