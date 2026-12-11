<#
.SYNOPSIS
  Optional administrator-approved local service for TailAssist Windows lock/UAC access.
  The ordinary TailAssist installer and desktop manifest remain per-user/asInvoker.
  This action copies a trusted host to Program Files; restart that copy afterwards.
#>
param([switch]$Uninstall,[switch]$Elevated,[string]$OwnerSID)
$ErrorActionPreference = 'Stop'
$ServiceName = 'TailAssistRemoteUnlock'
$Source = Split-Path -Parent $MyInvocation.MyCommand.Path
$Destination = Join-Path $env:ProgramFiles 'TailAssist'
$DataRoot = Join-Path $env:ProgramData 'TailAssist'
$ConfigDir = Join-Path $DataRoot 'RemoteUnlock'
$Identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$IsAdmin = ([Security.Principal.WindowsPrincipal]$Identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (!$Elevated -and !$IsAdmin) {
  $OwnerSID = $Identity.User.Value
  $Script = [System.Management.Automation.Language.CodeGeneration]::EscapeSingleQuotedStringContent($MyInvocation.MyCommand.Path)
  $SafeOwnerSID = [System.Management.Automation.Language.CodeGeneration]::EscapeSingleQuotedStringContent($OwnerSID)
  $Command = "& '$Script' -Elevated -OwnerSID '$SafeOwnerSID'"
  if ($Uninstall) { $Command += ' -Uninstall' }
  $Encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($Command))
  $Child = Start-Process -FilePath (Join-Path $PSHOME 'powershell.exe') -Verb RunAs -ArgumentList @('-NoProfile','-ExecutionPolicy','Bypass','-EncodedCommand',$Encoded) -Wait -PassThru
  if ($Child.ExitCode -ne 0) { throw "Remote unlock setup failed (exit $($Child.ExitCode))." }
  exit 0
}
if (!$IsAdmin) { throw 'Administrator approval is required to install or remove remote unlock.' }
if (!$OwnerSID) { $OwnerSID = $Identity.User.Value }
if ($OwnerSID -notmatch '^S-1-5-21-\d+-\d+-\d+-\d+$' -and $OwnerSID -notmatch '^S-1-12-1-\d+-\d+-\d+-\d+$') { throw 'An interactive Windows account SID is required.' }
$Owner = New-Object Security.Principal.SecurityIdentifier($OwnerSID)

function Assert-NoReparse([string]$Path) {
  $Next = [IO.Path]::GetFullPath($Path)
  while ($Next) {
    if (Test-Path -LiteralPath $Next) {
      if (([IO.File]::GetAttributes($Next)) -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $Next" }
    }
    $Parent = Split-Path -Parent $Next
    if ($Parent -eq $Next) { break }
    $Next = $Parent
  }
}

function Test-TrustedOwner([string]$Path) {
  if (!(Test-Path -LiteralPath $Path)) { return $false }
  try {
    $OwnerSidValue = (Get-Acl -LiteralPath $Path).GetOwner([Security.Principal.SecurityIdentifier]).Value
    return ($OwnerSidValue -eq 'S-1-5-18' -or $OwnerSidValue -eq 'S-1-5-32-544')
  } catch {
    return $false
  }
}

function Remove-DirectorySafely([string]$Path) {
  Assert-NoReparse $Path
  if (!(Test-Path -LiteralPath $Path)) { return }
  $RootAttr = [IO.File]::GetAttributes($Path)
  if ($RootAttr -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $Path" }
  if (!($RootAttr -band [IO.FileAttributes]::Directory)) {
    if ($RootAttr -band [IO.FileAttributes]::ReadOnly) {
      [IO.File]::SetAttributes($Path, ($RootAttr -band (-bnot [IO.FileAttributes]::ReadOnly)))
    }
    [IO.File]::Delete($Path)
    return
  }
  $Stack = New-Object 'System.Collections.Generic.Stack[string]'
  $DirsToRemove = New-Object 'System.Collections.Generic.List[string]'
  $Stack.Push($Path)
  while ($Stack.Count -gt 0) {
    $Dir = $Stack.Pop()
    $DirAttr = [IO.File]::GetAttributes($Dir)
    if ($DirAttr -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $Dir" }
    $DirsToRemove.Add($Dir)
    foreach ($File in [IO.Directory]::GetFiles($Dir)) {
      $FileAttr = [IO.File]::GetAttributes($File)
      if ($FileAttr -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $File" }
      if ($FileAttr -band [IO.FileAttributes]::ReadOnly) {
        [IO.File]::SetAttributes($File, ($FileAttr -band (-bnot [IO.FileAttributes]::ReadOnly)))
      }
      [IO.File]::Delete($File)
    }
    foreach ($SubDir in [IO.Directory]::GetDirectories($Dir)) {
      $SubAttr = [IO.File]::GetAttributes($SubDir)
      if ($SubAttr -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $SubDir" }
      $Stack.Push($SubDir)
    }
  }
  for ($i = $DirsToRemove.Count - 1; $i -ge 0; $i--) {
    $Dir = $DirsToRemove[$i]
    $DirAttr = [IO.File]::GetAttributes($Dir)
    if ($DirAttr -band [IO.FileAttributes]::ReparsePoint) { throw "Refusing reparse point: $Dir" }
    if ($DirAttr -band [IO.FileAttributes]::ReadOnly) {
      [IO.File]::SetAttributes($Dir, ($DirAttr -band (-bnot [IO.FileAttributes]::ReadOnly)))
    }
    [IO.Directory]::Delete($Dir, $false)
  }
}

function Protect-Directory([string]$Path) {
  Assert-NoReparse $Path
  New-Item -ItemType Directory -Path $Path -Force | Out-Null
  Assert-NoReparse $Path
  $ACL = New-Object Security.AccessControl.DirectorySecurity
  $ACL.SetAccessRuleProtection($true,$false)
  foreach ($SID in @('S-1-5-18','S-1-5-32-544')) {
    $Rule = New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier($SID)),'FullControl','ContainerInherit,ObjectInherit','None','Allow')
    $ACL.AddAccessRule($Rule)
  }
  $ACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($Owner,'ReadAndExecute','ContainerInherit,ObjectInherit','None','Allow')))
  $ACL.SetOwner((New-Object Security.Principal.SecurityIdentifier('S-1-5-32-544')))
  Set-Acl -LiteralPath $Path -AclObject $ACL
}

function Protect-File([string]$Path) {
  Assert-NoReparse $Path
  $ACL = New-Object Security.AccessControl.FileSecurity
  $ACL.SetAccessRuleProtection($true,$false)
  foreach ($SID in @('S-1-5-18','S-1-5-32-544')) {
    $ACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier($SID)),'FullControl','Allow')))
  }
  $ACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule($Owner,'ReadAndExecute','Allow')))
  $ACL.SetOwner((New-Object Security.Principal.SecurityIdentifier('S-1-5-32-544')))
  Set-Acl -LiteralPath $Path -AclObject $ACL
}

function Copy-FreshFile([string]$SourcePath,[string]$DestPath) {
  Assert-NoReparse $SourcePath
  Assert-NoReparse $DestPath
  # Fresh objects remove preseeded hardlinks, explicit ACEs, owners and open handles.
  if (Test-Path -LiteralPath $DestPath) {
    Remove-DirectorySafely $DestPath
  }
  [IO.File]::Copy($SourcePath,$DestPath,$false)
  Protect-File $DestPath
}

function Assert-ValidSignature([string]$Path) {
  $Ext = [IO.Path]::GetExtension($Path)
  if ($Ext -ne '.exe' -and $Ext -ne '.ps1') { return }
  $Sig = Get-AuthenticodeSignature -LiteralPath $Path
  switch ($Sig.Status) {
    'Valid' { return }
    'NotSigned' {
      Write-Warning "Unsigned package binary/script allowed for local/dev build: $(Split-Path -Leaf $Path)"
      return
    }
    default {
      throw "Refusing file with invalid Authenticode signature ($(Split-Path -Leaf $Path): $($Sig.Status) - $($Sig.StatusMessage))"
    }
  }
}

function ConvertTo-Win32Arg([string]$Value) {
  if ($Value.Length -gt 0 -and $Value -notmatch '[\s"]') { return $Value }
  $Escaped = [regex]::Replace($Value,'(\\*)"','$1$1\"')
  $Escaped = [regex]::Replace($Escaped,'(\\+)$','$1$1')
  return '"' + $Escaped + '"'
}

function Invoke-Sc([string[]]$Arguments) {
  $Psi = New-Object Diagnostics.ProcessStartInfo
  $Psi.FileName = "$env:SystemRoot\System32\sc.exe"
  $Psi.Arguments = (($Arguments | ForEach-Object { ConvertTo-Win32Arg $_ }) -join ' ')
  $Psi.UseShellExecute = $false
  $Psi.CreateNoWindow = $true
  $Psi.RedirectStandardOutput = $true
  $Psi.RedirectStandardError = $true
  $Proc = [Diagnostics.Process]::Start($Psi)
  try {
    $OutTask = $Proc.StandardOutput.ReadToEndAsync()
    $ErrTask = $Proc.StandardError.ReadToEndAsync()
    $Proc.WaitForExit()
    $null = $OutTask.Result
    $null = $ErrTask.Result
    return $Proc.ExitCode
  } finally {
    $Proc.Dispose()
  }
}

$Existing = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
if ($Uninstall) {
  $MutationStarted = $true
  if ($Existing) {
    Stop-Service -Name $ServiceName -Force
    $Existing.WaitForStatus('Stopped',[TimeSpan]::FromSeconds(15))
    if ((Invoke-Sc @('delete',$ServiceName)) -ne 0) { throw 'Could not unregister remote unlock.' }
  }
  if (Test-Path -LiteralPath $ConfigDir) { Remove-DirectorySafely $ConfigDir }
  Write-Host 'Remote unlock removed. TailAssist remains installed.'
  exit 0
}

$Files = @('tailassist-windows-service.exe','tailassist-desktop.exe','tailassist-agent.exe','tailassist-updater.exe','tailassist-win-capture.exe','tailassist-desktop.exe.manifest','ffmpeg.exe','tailassist.ico','Install-RemoteUnlock.ps1','Install-VirtualDisplay.ps1','LICENSE','README.md')
$Required = @('tailassist-windows-service.exe','tailassist-desktop.exe','tailassist-agent.exe','Install-RemoteUnlock.ps1','Install-VirtualDisplay.ps1')
# All package, running-host and file-lock checks precede stopping a working service.
foreach ($File in $Required) {
  $From = Join-Path $Source $File
  Assert-NoReparse $From
  if (!(Test-Path -LiteralPath $From -PathType Leaf)) { throw "Missing package file: $File" }
}
$SourceHashes = @{}
foreach ($File in $Files) {
  $From = Join-Path $Source $File
  if (Test-Path -LiteralPath $From -PathType Leaf) {
    Assert-NoReparse $From
    $SourceHashes[$File] = (Get-FileHash -Algorithm SHA256 -LiteralPath $From).Hash
  }
}
$RunningHosts = Get-CimInstance -ClassName Win32_Process -Filter "Name='tailassist-desktop.exe' OR Name='tailassist-agent.exe'" | Where-Object {
  $_.ExecutablePath -and [string]::Equals((Split-Path -Parent $_.ExecutablePath),$Destination,[StringComparison]::OrdinalIgnoreCase)
}
if ($RunningHosts) { throw 'Close the protected Program Files TailAssist desktop/agent before reinstalling remote unlock. The existing service has not been stopped.' }
foreach ($File in $Files) {
  $To = Join-Path $Destination $File
  Assert-NoReparse $To
  if ($File -ne 'tailassist-windows-service.exe' -and (Test-Path -LiteralPath $To -PathType Leaf)) {
    $Handle = [IO.File]::Open($To,[IO.FileMode]::Open,[IO.FileAccess]::Read,[IO.FileShare]::None)
    $Handle.Dispose()
  }
}
$PreviousService = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
if ($Existing -and !$PreviousService) { throw 'Could not read the existing service registration; it has not been stopped.' }
$WasRunning = $Existing -and $Existing.Status -eq 'Running'
$OldOwner = $Owner
$ConfigPath = Join-Path $ConfigDir 'config.json'
$OldConfig = $null
if ($Existing -and (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) {
  Assert-NoReparse $ConfigPath
  if ((Test-TrustedOwner $ConfigDir) -and (Test-TrustedOwner $ConfigPath)) {
    $CandidateConfig = [IO.File]::ReadAllBytes($ConfigPath)
    try {
      $OldOwnerSID = ([Text.Encoding]::UTF8.GetString($CandidateConfig) | ConvertFrom-Json).owner_sid
      if ($OldOwnerSID -match '^S-1-5-21-\d+-\d+-\d+-\d+$' -or $OldOwnerSID -match '^S-1-12-1-\d+-\d+-\d+-\d+$') {
        $OldOwner = New-Object Security.Principal.SecurityIdentifier($OldOwnerSID)
        $OldConfig = $CandidateConfig
      }
    } catch {
      $OldConfig = $null
    }
  }
}
Protect-Directory $DataRoot
$Stage = Join-Path $DataRoot ('RemoteUnlock-Setup-'+[Guid]::NewGuid().ToString('N'))
Protect-Directory $Stage
$NewFiles = Join-Path $Stage 'new'
$Backup = Join-Path $Stage 'backup'
Protect-Directory $NewFiles
Protect-Directory $Backup
$BackedUp = @{}
$Touched = @()
$ConfigTouched = $false
$CreatedService = $false
$KeepStage = $false
$MutationStarted = $false
try {
  foreach ($File in $Files) {
    $From = Join-Path $Source $File
    if ($SourceHashes.ContainsKey($File)) {
      $Staged = Join-Path $NewFiles $File
      Copy-FreshFile $From $Staged
      if ((Get-FileHash -Algorithm SHA256 -LiteralPath $Staged).Hash -ne $SourceHashes[$File]) { throw "Package changed while staging: $File" }
      Assert-ValidSignature $Staged
    }
    $To = Join-Path $Destination $File
    if (Test-Path -LiteralPath $To -PathType Leaf) {
      $Saved = Join-Path $Backup $File
      Copy-FreshFile $To $Saved
      $BackedUp[$File] = $true
    }
  }
  # Staging and recoverable backups are complete before the only disruptive step.
  $MutationStarted = $true
  if ($Existing) {
    Stop-Service -Name $ServiceName -Force
    $Existing.WaitForStatus('Stopped',[TimeSpan]::FromSeconds(15))
  }
  Protect-Directory $Destination
  Protect-Directory $ConfigDir
  foreach ($File in $Files) {
    if (!$SourceHashes.ContainsKey($File)) { continue }
    $To = Join-Path $Destination $File
    Assert-NoReparse $To
    $Touched += ,$File
    Copy-FreshFile (Join-Path $NewFiles $File) $To
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath $To).Hash -ne $SourceHashes[$File]) { throw "Installed file verification failed: $File" }
  }
  $ServicePath = Join-Path $Destination 'tailassist-windows-service.exe'
  $QuotedServicePath = '"' + $ServicePath + '"'
  $Clients = @{}
  foreach ($File in @('tailassist-desktop.exe','tailassist-agent.exe')) {
    $Clients[(Join-Path $Destination $File)] = $SourceHashes[$File].ToLowerInvariant()
  }
  $Config = @{
    owner_sid    = $OwnerSID
    service_path = $ServicePath
    service_hash = $SourceHashes['tailassist-windows-service.exe'].ToLowerInvariant()
    clients      = $Clients
  }
  Assert-NoReparse $ConfigPath
  $ConfigTouched = $true
  if (Test-Path -LiteralPath $ConfigPath) { Remove-DirectorySafely $ConfigPath }
  [IO.File]::WriteAllText($ConfigPath,($Config | ConvertTo-Json -Depth 4),(New-Object Text.UTF8Encoding($false)))
  Protect-File $ConfigPath
  if (!$Existing) {
    New-Service -Name $ServiceName -DisplayName 'TailAssist Remote Unlock' -BinaryPathName $QuotedServicePath -StartupType Automatic -Description 'Local-only secure desktop broker; requires approved host, active owner and five-second control lease.' | Out-Null
    $CreatedService = $true
  } else {
    if ((Invoke-Sc @('config',$ServiceName,'binPath=',$QuotedServicePath,'start=','auto','obj=','LocalSystem')) -ne 0) {
      throw 'Could not update the protected service configuration.'
    }
  }
  $RegisteredService = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
  if (!$RegisteredService -or $RegisteredService.PathName -ne $QuotedServicePath) {
    throw "Protected service binary path verification failed: $($RegisteredService.PathName)"
  }
  $null = Invoke-Sc @('failure',$ServiceName,'reset=','86400','actions=','restart/5000/restart/15000')
  Start-Service -Name $ServiceName
  (Get-Service -Name $ServiceName).WaitForStatus('Running',[TimeSpan]::FromSeconds(15))
  Write-Host "Remote unlock installed. Restart TailAssist from $Destination\tailassist-desktop.exe."
} catch {
  $Failure = $_
  if (!$MutationStarted) { throw "Remote unlock package preparation failed; the existing service was not stopped: $Failure" }
  try {
    $Current = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($Current -and $Current.Status -ne 'Stopped') {
      Stop-Service -Name $ServiceName -Force
      $Current.WaitForStatus('Stopped',[TimeSpan]::FromSeconds(15))
    }
    $Owner = $OldOwner
    if ($Touched.Count) { Protect-Directory $Destination }
    foreach ($File in $Touched) {
      $To = Join-Path $Destination $File
      Assert-NoReparse $To
      if (Test-Path -LiteralPath $To) { Remove-DirectorySafely $To }
      if ($BackedUp.ContainsKey($File)) { Copy-FreshFile (Join-Path $Backup $File) $To }
    }
    if ($ConfigTouched) {
      if (Test-Path -LiteralPath $ConfigPath) { Remove-DirectorySafely $ConfigPath }
      if ($null -ne $OldConfig) {
        Protect-Directory $ConfigDir
        [IO.File]::WriteAllBytes($ConfigPath,$OldConfig)
        Protect-File $ConfigPath
      }
    }
    if ($CreatedService) {
      $null = Invoke-Sc @('delete',$ServiceName)
    } elseif ($Existing) {
      $Start = 'demand'
      if ($PreviousService.StartMode -eq 'Auto') { $Start = 'auto' } elseif ($PreviousService.StartMode -eq 'Disabled') { $Start = 'disabled' }
      $RestorePath = $PreviousService.PathName
      if ($RestorePath -and !$RestorePath.StartsWith('"') -and $RestorePath.Contains(' ') -and (Test-Path -LiteralPath $RestorePath -PathType Leaf)) {
        $RestorePath = '"' + $RestorePath + '"'
      }
      if ((Invoke-Sc @('config',$ServiceName,'binPath=',$RestorePath,'start=',$Start)) -ne 0) {
        throw 'Could not restore previous service registration.'
      }
      if ($WasRunning) { Start-Service -Name $ServiceName }
    }
  } catch {
    $KeepStage = $true
    throw "Setup failed: $Failure. Recovery also failed: $_. Protected backups retained at $Stage"
  }
  throw "Remote unlock setup failed and the previous installation was restored: $Failure"
} finally {
  if (!$KeepStage -and (Test-Path -LiteralPath $Stage)) {
    try { Remove-DirectorySafely $Stage } catch { Write-Warning "Protected setup staging remains at $Stage" }
  }
}
