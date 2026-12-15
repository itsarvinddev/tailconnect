<#
.SYNOPSIS
  Optional administrator-approved local service for TailConnect Windows lock/UAC access.
  The ordinary TailConnect installer and desktop manifest remain per-user/asInvoker.
  This action copies a trusted host to Program Files; restart that copy afterwards.
  So that a remote owner can send Ctrl+Alt+Del, it also lets services generate the
  secure attention sequence (SoftwareSASGeneration) when Windows does not already
  allow it. The previous value (or its absence) is recorded and -Uninstall puts
  it back, unless someone changed the value after setup.
#>
param([switch]$Uninstall,[switch]$Elevated,[string]$OwnerSID,[switch]$PolicyFunctionsOnly)
$ErrorActionPreference = 'Stop'

# SoftwareSASGeneration: 0 none, 1 services, 2 Ease of Access apps, 3 both.
# SendSAS from the LocalSystem service needs 1 or 3.
$SasPolicyKey = 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System'
$SasPolicyName = 'SoftwareSASGeneration'
# Value types the record can store and put back exactly.
$SasRecordKinds = @('DWord','QWord','String','ExpandString')

# Reads the value and its registry type, without expanding environment strings.
function Get-SasPolicy([string]$Key) {
  $Absent = [pscustomobject]@{ Present = $false; Kind = $null; Value = $null }
  if (!(Test-Path -LiteralPath $Key)) { return $Absent }
  $Item = Get-Item -LiteralPath $Key
  try {
    if (@($Item.GetValueNames()) -notcontains $SasPolicyName) { return $Absent }
    $Kind = $Item.GetValueKind($SasPolicyName).ToString()
    $Value = $Item.GetValue($SasPolicyName,$null,[Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
  } finally {
    $Item.Close()
  }
  return [pscustomobject]@{ Present = $true; Kind = $Kind; Value = $Value }
}

# Returns the value to write, or $null to leave the policy alone: services are
# already allowed, or the value has a type the record cannot put back.
function Get-SasPolicyTarget($Current) {
  if (!$Current.Present) { return 1 }
  if ($Current.Kind -eq 'DWord') {
    if ($Current.Value -eq 1 -or $Current.Value -eq 3) { return $null }
    if ($Current.Value -eq 2) { return 3 }
    return 1
  }
  if ($SasRecordKinds -contains $Current.Kind) { return 1 }
  return $null
}

# Returns a value as the .NET type New-ItemProperty writes for Kind, or $null
# when it does not fit that type.
function ConvertTo-SasRegistryValue([string]$Kind,$Value) {
  $IsInteger = ($Value -is [int]) -or ($Value -is [long])
  switch ($Kind) {
    'DWord' {
      if ($Value -is [int]) { return $Value }
      if ($IsInteger -and $Value -ge 0 -and $Value -le [uint32]::MaxValue) { return [BitConverter]::ToInt32([BitConverter]::GetBytes([uint32]$Value),0) }
      return $null
    }
    'QWord' { if ($IsInteger) { return [long]$Value }; return $null }
    'String' { if ($Value -is [string]) { return $Value }; return $null }
    'ExpandString' { if ($Value -is [string]) { return $Value }; return $null }
  }
  return $null
}

# Parses a policy record and checks its shape. Returns a normalized record, or
# $null for anything this script would not have written. A record from before
# the value type was saved has no kind: a number was a DWord, text a String.
function ConvertTo-SasRecord([string]$Json) {
  try { $Raw = ConvertFrom-Json -InputObject $Json } catch { return $null }
  if ($Raw -isnot [Management.Automation.PSCustomObject]) { return $null }
  $Names = @($Raw.PSObject.Properties | ForEach-Object { $_.Name })
  foreach ($Name in $Names) { if (@('present','kind','value','set') -notcontains $Name) { return $null } }
  foreach ($Name in @('present','value','set')) { if ($Names -notcontains $Name) { return $null } }
  if ($Raw.present -isnot [bool]) { return $null }
  if (!(($Raw.set -is [int]) -or ($Raw.set -is [long])) -or !($Raw.set -eq 1 -or $Raw.set -eq 3)) { return $null }
  if (!$Raw.present) {
    if ($null -ne $Raw.value -or $null -ne $Raw.kind) { return $null }
    return @{ present = $false; kind = $null; value = $null; set = [int]$Raw.set }
  }
  $Kind = $Raw.kind
  if ($null -eq $Kind) {
    if (($Raw.value -is [int]) -or ($Raw.value -is [long])) { $Kind = 'DWord' }
    elseif ($Raw.value -is [string]) { $Kind = 'String' }
    else { return $null }
  }
  if ($Kind -isnot [string] -or $SasRecordKinds -notcontains $Kind) { return $null }
  $Value = ConvertTo-SasRegistryValue $Kind $Raw.value
  if ($null -eq $Value) { return $null }
  return @{ present = $true; kind = $Kind; value = $Value; set = [int]$Raw.set }
}

# Decides what setup does. $Record is the trusted, validated record from an
# earlier setup, or $null. Returns the record to keep (or $null for none) and
# the value to write (or $null to leave the policy alone).
# - The recorded change is still in effect: keep the record, write nothing.
# - No record, or someone changed the value since: the current value is the
#   one uninstall must put back.
function Get-SasPolicyPlan($Current,$Record) {
  if ($null -ne $Record -and $Current.Present -and $Current.Kind -eq 'DWord' -and $Current.Value -eq $Record.set) {
    return @{ Record = $Record; Target = $null }
  }
  $Target = Get-SasPolicyTarget $Current
  if ($null -eq $Target) { return @{ Record = $null; Target = $null } }
  $Original = @{ present = $false; kind = $null; value = $null; set = $Target }
  if ($Current.Present) { $Original = @{ present = $true; kind = $Current.Kind; value = $Current.Value; set = $Target } }
  return @{ Record = $Original; Target = $Target }
}

# Makes the registry match State (Present, Kind, Value). Writes only on a difference.
function Set-SasPolicyState([string]$Key,$State) {
  $Current = Get-SasPolicy $Key
  if ($State.Present) {
    if ($Current.Present -and $Current.Kind -eq $State.Kind -and $Current.Value -ceq $State.Value) { return }
    if (!(Test-Path -LiteralPath $Key)) { New-Item -Path $Key -Force | Out-Null }
    New-ItemProperty -LiteralPath $Key -Name $SasPolicyName -PropertyType $State.Kind -Value $State.Value -Force | Out-Null
  } elseif ($Current.Present) {
    Remove-ItemProperty -LiteralPath $Key -Name $SasPolicyName
  }
}

# Writes Record as a new file. It never opens an existing file: a planted file,
# hardlink or open handle cannot carry over. $null leaves no record.
function Write-SasRecord([string]$Path,$Record) {
  if (Test-Path -LiteralPath $Path -PathType Leaf) { [IO.File]::Delete($Path) }
  if ($null -eq $Record) { return }
  $Bytes = (New-Object Text.UTF8Encoding($false)).GetBytes((ConvertTo-Json -InputObject $Record -Compress))
  $Stream = New-Object IO.FileStream($Path,[IO.FileMode]::CreateNew,[IO.FileAccess]::Write,[IO.FileShare]::None)
  try { $Stream.Write($Bytes,0,$Bytes.Length) } finally { $Stream.Dispose() }
}

# Puts back the value a validated record replaced, unless someone changed it
# since setup. Returns 'restored' or 'kept'. The caller removes the record.
function Restore-SasPolicy([string]$Key,$Record) {
  $Current = Get-SasPolicy $Key
  if (!($Current.Present -and $Current.Kind -eq 'DWord' -and $Current.Value -eq $Record.set)) { return 'kept' }
  Set-SasPolicyState $Key ([pscustomobject]@{ Present = $Record.present; Kind = $Record.kind; Value = $Record.value })
  return 'restored'
}
if ($PolicyFunctionsOnly) { return }
$ServiceName = 'TailAssistRemoteUnlock'
$ServiceDisplayName = 'TailConnect Remote Unlock'
$Source = Split-Path -Parent $MyInvocation.MyCommand.Path
# ProgramW6432 is the 64-bit Program Files for every process on 64-bit Windows.
# Prefer it, so a 32-bit parent (the uninstaller) cannot point this at the x86 folder.
$ProgramFilesNative = if ($env:ProgramW6432) { $env:ProgramW6432 } else { $env:ProgramFiles }
$Destination = Join-Path $ProgramFilesNative 'TailAssist'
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

# Returns the validated policy record from an earlier setup, or $null. Only a
# record in a directory that SYSTEM or Administrators already owned before this
# run, itself owned by them, counts: anyone can create the ProgramData folders
# before the first setup.
function Read-TrustedSasRecord([string]$Path,[string]$Dir) {
  if (!(Test-Path -LiteralPath $Path -PathType Leaf)) { return $null }
  if (!((Test-TrustedOwner $Dir) -and (Test-TrustedOwner $Path))) { return $null }
  return ConvertTo-SasRecord ([IO.File]::ReadAllText($Path))
}

$Existing = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
$SasRecord = Join-Path $ConfigDir 'sas-policy.json'
if ($Uninstall) {
  $MutationStarted = $true
  # The policy goes back first. If that fails, the service and the record stay
  # and uninstall can run again.
  if (Test-Path -LiteralPath $SasRecord) {
    Assert-NoReparse $SasRecord
    $Record = Read-TrustedSasRecord $SasRecord $ConfigDir
    if ($null -eq $Record) {
      Write-Warning 'The Ctrl+Alt+Del policy record was not written by this setup or cannot be read; SoftwareSASGeneration has been left as it is.'
    } else {
      $SasResult = Restore-SasPolicy $SasPolicyKey $Record
      if ($SasResult -eq 'restored') { Write-Host 'Restored the previous Ctrl+Alt+Del (SoftwareSASGeneration) policy.' }
      else { Write-Host 'The Ctrl+Alt+Del policy was changed after setup and has been left as it is.' }
    }
    Remove-DirectorySafely $SasRecord
  }
  if ($Existing) {
    Stop-Service -Name $ServiceName -Force
    $Existing.WaitForStatus('Stopped',[TimeSpan]::FromSeconds(15))
    if ((Invoke-Sc @('delete',$ServiceName)) -ne 0) { throw 'Could not unregister remote unlock.' }
  }
  if (Test-Path -LiteralPath $ConfigDir) { Remove-DirectorySafely $ConfigDir }
  # The broker binary is useless without its registration; the protected host copy stays.
  $InstalledService = Join-Path $Destination 'tailassist-windows-service.exe'
  if (Test-Path -LiteralPath $InstalledService -PathType Leaf) { Remove-DirectorySafely $InstalledService }
  Write-Host 'Remote unlock removed. TailConnect remains installed.'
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
if ($RunningHosts) { throw 'Close the TailConnect desktop app and agent in Program Files before reinstalling remote unlock. The existing service has not been stopped.' }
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
# Read before any directory is protected: protecting it would make a record
# planted there look trusted.
$SasRecordBefore = $null
if (Test-Path -LiteralPath $SasRecord) {
  Assert-NoReparse $SasRecord
  $SasRecordBefore = Read-TrustedSasRecord $SasRecord $ConfigDir
  if ($null -eq $SasRecordBefore) { Write-Warning 'Replacing a Ctrl+Alt+Del policy record that this setup did not write.' }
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
$SasRecordTouched = $false
$SasValueWritten = $false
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
    New-Service -Name $ServiceName -DisplayName $ServiceDisplayName -BinaryPathName $QuotedServicePath -StartupType Automatic -Description 'Local-only secure desktop broker; requires approved host, active owner and five-second control lease.' | Out-Null
    $CreatedService = $true
  } else {
    if ((Invoke-Sc @('config',$ServiceName,'binPath=',$QuotedServicePath,'start=','auto','obj=','LocalSystem','DisplayName=',$ServiceDisplayName)) -ne 0) {
      throw 'Could not update the protected service configuration.'
    }
  }
  $RegisteredService = Get-CimInstance -ClassName Win32_Service -Filter "Name='$ServiceName'"
  if (!$RegisteredService -or $RegisteredService.PathName -ne $QuotedServicePath) {
    throw "Protected service binary path verification failed: $($RegisteredService.PathName)"
  }
  $null = Invoke-Sc @('failure',$ServiceName,'reset=','86400','actions=','restart/5000/restart/15000')
  # The record is always written fresh, and before the value, so a failure
  # cannot lose the original. The rollback below puts back both as they were.
  Assert-NoReparse $SasRecord
  $SasBefore = Get-SasPolicy $SasPolicyKey
  $SasPlan = Get-SasPolicyPlan $SasBefore $SasRecordBefore
  $SasRecordTouched = $true
  if (Test-Path -LiteralPath $SasRecord) { Remove-DirectorySafely $SasRecord }
  Write-SasRecord $SasRecord $SasPlan.Record
  if ($null -ne $SasPlan.Record) { Protect-File $SasRecord }
  if ($null -ne $SasPlan.Target) {
    $SasValueWritten = $true
    Set-SasPolicyState $SasPolicyKey ([pscustomobject]@{ Present = $true; Kind = 'DWord'; Value = [int]$SasPlan.Target })
    Write-Host 'Allowed the remote unlock service to send Ctrl+Alt+Del (SoftwareSASGeneration); uninstall restores the previous value.'
  } elseif (!($SasBefore.Present -and $SasBefore.Kind -eq 'DWord' -and ($SasBefore.Value -eq 1 -or $SasBefore.Value -eq 3))) {
    Write-Warning 'SoftwareSASGeneration has a registry type this setup cannot restore, so it was left as it is; remote Ctrl+Alt+Del needs it to be the DWORD 1 or 3.'
  }
  Start-Service -Name $ServiceName
  (Get-Service -Name $ServiceName).WaitForStatus('Running',[TimeSpan]::FromSeconds(15))
  Write-Host "Remote unlock installed. Restart TailConnect from $Destination\tailassist-desktop.exe."
} catch {
  $Failure = $_
  if (!$MutationStarted) { throw "Remote unlock package preparation failed; the existing service was not stopped: $Failure" }
  # Each recovery step stands alone. A file an attacker holds open must not
  # stop the steps after it: above all the service registration is always
  # removed or put back, whatever happened to the files.
  $Recovery = @()
  try {
    $Current = Get-Service -Name $ServiceName -ErrorAction SilentlyContinue
    if ($Current -and $Current.Status -ne 'Stopped') {
      Stop-Service -Name $ServiceName -Force
      $Current.WaitForStatus('Stopped',[TimeSpan]::FromSeconds(15))
    }
  } catch { $Recovery += "stop service: $_" }
  $Owner = $OldOwner
  try {
    if ($Touched.Count) { Protect-Directory $Destination }
  } catch { $Recovery += "protect program folder: $_" }
  foreach ($File in $Touched) {
    try {
      $To = Join-Path $Destination $File
      Assert-NoReparse $To
      if (Test-Path -LiteralPath $To) { Remove-DirectorySafely $To }
      if ($BackedUp.ContainsKey($File)) { Copy-FreshFile (Join-Path $Backup $File) $To }
    } catch { $Recovery += "restore ${File}: $_" }
  }
  # Value first, then the record, both as this run found them. A record
  # this setup did not write is not put back.
  if ($SasValueWritten) {
    try {
      Set-SasPolicyState $SasPolicyKey $SasBefore
      $SasValueWritten = $false
    } catch { $Recovery += "restore Ctrl+Alt+Del policy: $_" }
  }
  if ($SasRecordTouched) {
    try {
      if (Test-Path -LiteralPath $SasRecord) { Remove-DirectorySafely $SasRecord }
      if ($null -ne $SasRecordBefore) {
        Protect-Directory $ConfigDir
        Write-SasRecord $SasRecord $SasRecordBefore
        Protect-File $SasRecord
      }
      $SasRecordTouched = $false
    } catch { $Recovery += "restore policy record: $_" }
  }
  if ($ConfigTouched) {
    try {
      if (Test-Path -LiteralPath $ConfigPath) { Remove-DirectorySafely $ConfigPath }
      if ($null -ne $OldConfig) {
        Protect-Directory $ConfigDir
        [IO.File]::WriteAllBytes($ConfigPath,$OldConfig)
        Protect-File $ConfigPath
      }
    } catch { $Recovery += "restore service settings: $_" }
  }
  try {
    if ($CreatedService) {
      if ((Invoke-Sc @('delete',$ServiceName)) -ne 0) { throw 'sc delete failed' }
    } elseif ($Existing) {
      $Start = 'demand'
      if ($PreviousService.StartMode -eq 'Auto') { $Start = 'auto' } elseif ($PreviousService.StartMode -eq 'Disabled') { $Start = 'disabled' }
      $RestorePath = $PreviousService.PathName
      if ($RestorePath -and !$RestorePath.StartsWith('"') -and $RestorePath.Contains(' ') -and (Test-Path -LiteralPath $RestorePath -PathType Leaf)) {
        $RestorePath = '"' + $RestorePath + '"'
      }
      if ((Invoke-Sc @('config',$ServiceName,'binPath=',$RestorePath,'start=',$Start,'DisplayName=',$PreviousService.DisplayName)) -ne 0) {
        throw 'Could not restore previous service registration.'
      }
      # Start the previous service only if its files and settings are back.
      if ($WasRunning -and $Recovery.Count -eq 0) { Start-Service -Name $ServiceName }
    }
  } catch { $Recovery += "service registration: $_" }
  if ($Recovery.Count) {
    $KeepStage = $true
    throw "Setup failed: $Failure. Recovery was incomplete: $($Recovery -join '; '). Protected backups retained at $Stage"
  }
  throw "Remote unlock setup failed and the previous installation was restored: $Failure"
} finally {
  if (!$KeepStage -and (Test-Path -LiteralPath $Stage)) {
    try { Remove-DirectorySafely $Stage } catch { Write-Warning "Protected setup staging remains at $Stage" }
  }
}
