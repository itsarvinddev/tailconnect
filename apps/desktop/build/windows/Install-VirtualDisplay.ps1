<# Optional signed VirtualDrivers VDD installation, fixed version 26.12.3.
   Hashes originate from official GitHub release metadata. No trust roots, test
   signing, driver-signature enforcement, or arbitrary executables are changed. #>
param([Parameter(Mandatory=$true)][string]$DriverArchive,[Parameter(Mandatory=$true)][string]$HelperArchive,[switch]$Elevated)
$ErrorActionPreference = 'Stop'
$Identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$IsAdmin = ([Security.Principal.WindowsPrincipal]$Identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (!$Elevated -and !$IsAdmin) {
  $Script = [System.Management.Automation.Language.CodeGeneration]::EscapeSingleQuotedStringContent($MyInvocation.MyCommand.Path)
  $D = [System.Management.Automation.Language.CodeGeneration]::EscapeSingleQuotedStringContent($DriverArchive)
  $H = [System.Management.Automation.Language.CodeGeneration]::EscapeSingleQuotedStringContent($HelperArchive)
  $Command = "& '$Script' -Elevated -DriverArchive '$D' -HelperArchive '$H'"
  $Encoded = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($Command))
  $Child = Start-Process -FilePath (Join-Path $PSHOME 'powershell.exe') -Verb RunAs -ArgumentList @('-NoProfile','-ExecutionPolicy','Bypass','-EncodedCommand',$Encoded) -Wait -PassThru
  if ($Child.ExitCode -ne 0) { throw "Virtual driver setup failed (exit $($Child.ExitCode))." }
  exit 0
}
if (!$IsAdmin) { throw 'Windows administrator approval is required for driver installation.' }
$NativeArch = [Environment]::GetEnvironmentVariable('PROCESSOR_ARCHITEW6432')
if (!$NativeArch) { $NativeArch = $env:PROCESSOR_ARCHITECTURE }
if ($NativeArch -eq 'ARM64') {
  $DriverHash = '7cab01391c58219fd37d04d01114a1f9b55241c321b3b0b074ffbaa3868c2274'
  $HelperArch = 'ARM64'
} elseif ($NativeArch -eq 'AMD64') {
  $DriverHash = '9238068c6288e05445381e7bfb111d71e1a554d44f5f9293d5156d181c83c066'
  $HelperArch = 'x64'
} else {
  throw 'Only x64 and ARM64 Windows are supported.'
}
$HelperHash = 'a15557da24a9efca203158de3b43b0eaf982db231f0194031f1ed428bc13e669'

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

function Protect-Folder([string]$Path) {
  Assert-NoReparse $Path
  New-Item -ItemType Directory -Force -Path $Path | Out-Null
  Assert-NoReparse $Path
  $ACL = New-Object Security.AccessControl.DirectorySecurity
  $ACL.SetAccessRuleProtection($true,$false)
  foreach ($SID in @('S-1-5-18','S-1-5-32-544')) {
    $ACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier($SID)),'FullControl','ContainerInherit,ObjectInherit','None','Allow')))
  }
  $ACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier('S-1-5-32-545')),'ReadAndExecute','ContainerInherit,ObjectInherit','None','Allow')))
  $ACL.SetOwner((New-Object Security.Principal.SecurityIdentifier('S-1-5-32-544')))
  Set-Acl -LiteralPath $Path -AclObject $ACL
}

$Root = Join-Path $env:ProgramData 'TailAssist'
Protect-Folder $Root
$Destination = Join-Path $Root 'VirtualDisplay'
Protect-Folder $Destination
$Stage = Join-Path $Destination ([Guid]::NewGuid().ToString('N'))
Protect-Folder $Stage
$AddedPublisherCert = $false
$PublisherPath = $null
$Package = Join-Path $Destination '26.12.3'
$SettingsDir = Join-Path $Destination 'Settings-26.12.3'
$PackageTouched = $false
$SettingsTouched = $false
$RegPath = 'HKLM:\SOFTWARE\MikeTheTech\VirtualDisplayDriver'
$RegKeyExisted = $false
$HadPrevVddPath = $false
$PrevVddPath = $null
$RegTouched = $false
try {
  # Copy before verification: the user-writable source cannot change the protected bytes after hashing.
  Assert-NoReparse $DriverArchive
  Assert-NoReparse $HelperArchive
  [IO.File]::Copy($DriverArchive,(Join-Path $Stage 'driver.zip'),$false)
  [IO.File]::Copy($HelperArchive,(Join-Path $Stage 'helper.zip'),$false)
  foreach ($Pair in @(@('driver.zip',$DriverHash),@('helper.zip',$HelperHash))) {
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $Stage $Pair[0])).Hash -ne $Pair[1]) {
      throw 'Pinned driver/helper SHA256 verification failed.'
    }
  }
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  function Expand-Confined([string]$Archive,[string]$Output) {
    New-Item -ItemType Directory -Force -Path $Output | Out-Null
    $Zip = [IO.Compression.ZipFile]::OpenRead($Archive)
    $Seen = @{}
    $Total = 0L
    try {
      if ($Zip.Entries.Count -gt 128) { throw 'Archive entry count exceeded.' }
      foreach ($Entry in $Zip.Entries) {
        $Name = $Entry.FullName.Replace('\','/')
        $Parts = $Name.TrimEnd('/').Split('/')
        if ($Name.StartsWith('/') -or $Name.Contains(':')) { throw 'Unsafe archive path.' }
        foreach ($Part in $Parts) {
          if (!$Part -or $Part -eq '.' -or $Part -eq '..' -or $Part.TrimEnd(' ','.') -ne $Part -or $Part -match '[<>"|?*]' -or $Part -match '^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(\.|$)') {
            throw 'Unsafe archive segment.'
          }
        }
        if (($Entry.ExternalAttributes -band 0xF0000000) -eq 0xA0000000) { throw 'Archive symlink denied.' }
        $Target = [IO.Path]::GetFullPath((Join-Path $Output $Name))
        $Base = [IO.Path]::GetFullPath($Output).TrimEnd('\') + '\'
        if (!$Target.StartsWith($Base,[StringComparison]::OrdinalIgnoreCase) -or $Seen.ContainsKey($Target)) {
          throw 'Archive confinement/duplicate check failed.'
        }
        $Seen[$Target] = $true
        $Total += $Entry.Length
        if ($Total -gt 67108864 -or $Entry.Length -gt 33554432) { throw 'Archive expansion limit exceeded.' }
        if ($Name.EndsWith('/')) {
          New-Item -ItemType Directory -Path $Target -Force | Out-Null
        } else {
          New-Item -ItemType Directory -Path (Split-Path -Parent $Target) -Force | Out-Null
          [IO.Compression.ZipFileExtensions]::ExtractToFile($Entry,$Target,$false)
        }
      }
    } finally {
      $Zip.Dispose()
    }
  }
  $Driver = Join-Path $Stage 'driver'
  $Helper = Join-Path $Stage 'helper'
  Expand-Confined (Join-Path $Stage 'driver.zip') $Driver
  Expand-Confined (Join-Path $Stage 'helper.zip') $Helper
  foreach ($Name in @('MttVDD.inf','MttVDD.cat','MttVDD.dll','vdd_settings.xml')) {
    if (!(Test-Path -LiteralPath (Join-Path $Driver $Name) -PathType Leaf)) { throw "Missing pinned driver file: $Name" }
  }
  $CatalogPath = Join-Path $Driver 'MttVDD.cat'
  $Catalog = Get-AuthenticodeSignature -LiteralPath $CatalogPath
  if ($Catalog.Status -ne 'Valid' -or !$Catalog.SignerCertificate -or $Catalog.SignerCertificate.Subject -notmatch 'CN=(SignPath Foundation|Microsoft Windows Hardware Compatibility Publisher|Microsoft Corporation)(,|$)') {
    throw 'The driver catalog must have a valid trusted official signature. Test-signed/untrusted drivers are refused.'
  }
  if (Get-Command Test-FileCatalog -ErrorAction SilentlyContinue) {
    $CatCheck = Test-FileCatalog -CatalogFilePath $CatalogPath -Path $Driver -Detailed
    if (!$CatCheck -or !$CatCheck.CatalogItems -or $CatCheck.CatalogItems.Count -eq 0) {
      throw 'Driver catalog verification failed: catalog contains no file hashes.'
    }
    $CatMap = @{}
    foreach ($Key in $CatCheck.CatalogItems.Keys) {
      $Norm = $Key.Replace('\','/').ToLowerInvariant()
      if ($Norm.StartsWith('./')) { $Norm = $Norm.Substring(2) }
      $CatMap[$Norm] = $CatCheck.CatalogItems[$Key]
    }
    $PathMap = @{}
    foreach ($Key in $CatCheck.PathItems.Keys) {
      $Norm = $Key.Replace('\','/').ToLowerInvariant()
      if ($Norm.StartsWith('./')) { $Norm = $Norm.Substring(2) }
      $PathMap[$Norm] = $CatCheck.PathItems[$Key]
    }
    foreach ($Key in $CatMap.Keys) {
      if (!$PathMap.ContainsKey($Key) -or $PathMap[$Key] -ne $CatMap[$Key]) {
        throw "Driver catalog hash mismatch for $Key."
      }
    }
    foreach ($RequiredSigned in @('mttvdd.inf','mttvdd.dll')) {
      if (!$CatMap.ContainsKey($RequiredSigned)) {
        throw "Driver catalog does not cover required file: $RequiredSigned"
      }
    }
  }
  $Installed = Get-PnpDevice -ErrorAction SilentlyContinue | Where-Object { $_.InstanceId -like 'ROOT\MTTVDD\*' }
  if ($Installed) {
    throw 'A Virtual Display Driver is already installed. Use its official manager to update it; TailAssist will not replace another driver installation.'
  }
  # Windows requires publisher trust for this community-signed UMDF package.
  # Trust only the verified leaf signer, never certificate roots/intermediates.
  $PublisherPath = 'Cert:\LocalMachine\TrustedPublisher\' + $Catalog.SignerCertificate.Thumbprint
  if (!(Test-Path -LiteralPath $PublisherPath)) {
    $PublisherFile = Join-Path $Stage 'approved-publisher.cer'
    [IO.File]::WriteAllBytes($PublisherFile,$Catalog.SignerCertificate.Export([Security.Cryptography.X509Certificates.X509ContentType]::Cert))
    Import-Certificate -FilePath $PublisherFile -CertStoreLocation 'Cert:\LocalMachine\TrustedPublisher' | Out-Null
    $AddedPublisherCert = $true
  }
  if (Test-Path -LiteralPath $Package) {
    if ([IO.Directory]::Exists($Package)) { Protect-Folder $Package }
    Remove-DirectorySafely $Package
  }
  $PackageTouched = $true
  Protect-Folder $Package
  foreach ($Name in @('MttVDD.inf','MttVDD.cat','MttVDD.dll','vdd_settings.xml')) {
    [IO.File]::Copy((Join-Path $Driver $Name),(Join-Path $Package $Name),$false)
  }
  # UMDF may create XML temp files and logs. Keep its writable settings separate
  # from the signed driver binaries; LocalService cannot replace executable images.
  if (Test-Path -LiteralPath $SettingsDir) {
    if ([IO.Directory]::Exists($SettingsDir)) { Protect-Folder $SettingsDir }
    Remove-DirectorySafely $SettingsDir
  }
  $SettingsTouched = $true
  Protect-Folder $SettingsDir
  [IO.File]::Copy((Join-Path $Driver 'vdd_settings.xml'),(Join-Path $SettingsDir 'vdd_settings.xml'),$false)
  $SettingsACL = Get-Acl -LiteralPath $SettingsDir
  $SettingsACL.AddAccessRule((New-Object Security.AccessControl.FileSystemAccessRule((New-Object Security.Principal.SecurityIdentifier('S-1-5-19')),'Modify','ContainerInherit,ObjectInherit','None','Allow')))
  Set-Acl -LiteralPath $SettingsDir -AclObject $SettingsACL
  $RegKeyExisted = Test-Path -LiteralPath $RegPath
  if ($RegKeyExisted) {
    $RegItem = Get-ItemProperty -LiteralPath $RegPath -Name 'VDDPATH' -ErrorAction SilentlyContinue
    if ($null -ne $RegItem -and $null -ne $RegItem.PSObject.Properties['VDDPATH']) {
      $HadPrevVddPath = $true
      $PrevVddPath = $RegItem.VDDPATH
    }
  }
  $RegTouched = $true
  New-Item -Path $RegPath -Force | Out-Null
  New-ItemProperty -Path $RegPath -Name VDDPATH -Value $SettingsDir -PropertyType String -Force | Out-Null
  $Nefcon = Join-Path $Helper ($HelperArch + '\nefconw.exe')
  if (!(Test-Path -LiteralPath $Nefcon -PathType Leaf)) { throw 'Pinned helper executable missing.' }
  $Process = Start-Process -FilePath $Nefcon -ArgumentList @('install',('"' + (Join-Path $Package 'MttVDD.inf') + '"'),'Root\MttVDD') -Wait -PassThru
  if ($Process.ExitCode -ne 0 -and $Process.ExitCode -ne 3010) {
    throw "Official driver installer failed (exit $($Process.ExitCode))."
  }
  Write-Host 'Signed Virtual Display Driver installed. Restart Windows if requested, then create a display in TailAssist.'
} catch {
  $InstallFailure = $_
  try {
    if ($RegTouched) {
      if ($HadPrevVddPath) {
        New-ItemProperty -Path $RegPath -Name VDDPATH -Value $PrevVddPath -PropertyType String -Force | Out-Null
      } elseif ($RegKeyExisted) {
        Remove-ItemProperty -Path $RegPath -Name VDDPATH -ErrorAction SilentlyContinue
      } else {
        Remove-Item -LiteralPath $RegPath -ErrorAction SilentlyContinue
      }
    }
    if ($SettingsTouched -and (Test-Path -LiteralPath $SettingsDir)) { Remove-DirectorySafely $SettingsDir }
    if ($PackageTouched -and (Test-Path -LiteralPath $Package)) { Remove-DirectorySafely $Package }
    if ($AddedPublisherCert -and $PublisherPath -and (Test-Path -LiteralPath $PublisherPath)) {
      Remove-Item -LiteralPath $PublisherPath -Force -ErrorAction SilentlyContinue
    }
  } catch {
    Write-Warning "Virtual driver rollback warning: $_"
  }
  throw $InstallFailure
} finally {
  if (Test-Path -LiteralPath $Stage) {
    try { Remove-DirectorySafely $Stage } catch { Write-Warning "Protected staging remains at $Stage" }
  }
}
