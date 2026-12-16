<#
Run on Windows with signtool.exe and makensis.exe on PATH. For a cross-build,
supply the SHA-256 recorded by the trusted builder, e.g.
  .\scripts\sign-windows.ps1 -Archive $zip -ArchiveSHA256 $digest -OutputDirectory .\signed

WINDOWS_SIGN_THUMBPRINT selects the code-signing certificate in CurrentUser\My.
The key can stay on a token or in a provider's Windows key storage service.
WINDOWS_TIMESTAMP_URL can override the RFC 3161 timestamp server.
WINDOWS_FFMPEG_SHA256 must match ffmpeg.exe when it is bundled.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory, ParameterSetName='Archive')][string]$Archive,
  [Parameter(Mandatory, ParameterSetName='Archive')][ValidatePattern('^[a-fA-F0-9]{64}$')][string]$ArchiveSHA256,
  [Parameter(Mandatory, ParameterSetName='Stage')][string]$StageDirectory,
  [Parameter(Mandatory, ParameterSetName='Stage')][string]$PackageName,
  [Parameter(Mandatory, ParameterSetName='Archive')]
  [Parameter(Mandatory, ParameterSetName='Stage')][string]$OutputDirectory,
  [Parameter(Mandatory, ParameterSetName='NSIS')][string]$Uninstaller
)

$ErrorActionPreference = 'Stop'
$thumbprint = $env:WINDOWS_SIGN_THUMBPRINT
$timestamp = $env:WINDOWS_TIMESTAMP_URL
if (!$timestamp) { $timestamp = 'http://timestamp.digicert.com' }
if ($thumbprint -notmatch '^[a-fA-F0-9]{40}$') {
  throw 'Set WINDOWS_SIGN_THUMBPRINT to the 40-hex certificate thumbprint.'
}
if ($timestamp -notmatch '^https?://\S+$') { throw 'Invalid WINDOWS_TIMESTAMP_URL.' }

function Assert-SigningIdentity {
  if ($env:OS -ne 'Windows_NT') { throw 'Authenticode signing requires Windows.' }
  $cert = Get-Item -LiteralPath "Cert:\CurrentUser\My\$thumbprint"
  if (!$cert.HasPrivateKey -or $cert.Subject -eq $cert.Issuer -or
      $cert.NotBefore -gt (Get-Date) -or $cert.NotAfter -lt (Get-Date)) {
    throw 'Select a current, CA-issued code-signing certificate with access to its private key.'
  }
}

function Protect-TailConnectFile([string]$Path) {
  # /sha1 identifies the certificate. Both document and timestamp use SHA-256.
  & signtool.exe sign /s My /sha1 $thumbprint /fd SHA256 /tr $timestamp /td SHA256 /d TailConnect $Path
  if ($LASTEXITCODE -ne 0) { throw "Signing or timestamping failed for $Path" }
  & signtool.exe verify /pa /all /tw $Path
  if ($LASTEXITCODE -ne 0) { throw "Authenticode verification failed for $Path" }
  $signature = Get-AuthenticodeSignature -LiteralPath $Path
  if ($signature.Status -ne 'Valid' -or !$signature.TimeStamperCertificate -or
      $signature.SignerCertificate.Thumbprint -ne $thumbprint) {
    throw "Untrusted, untimestamped or unexpected signature on $Path"
  }
}

if ($PSCmdlet.ParameterSetName -eq 'NSIS') {
  Assert-SigningIdentity
  # NSIS can hand off a .tmp file. Give the Windows SIP an executable suffix.
  $exe = Join-Path ([IO.Path]::GetTempPath()) ("tailconnect-uninstall-" + [guid]::NewGuid() + '.exe')
  try {
    Copy-Item -LiteralPath $Uninstaller -Destination $exe
    Protect-TailConnectFile $exe
    Copy-Item -LiteralPath $exe -Destination $Uninstaller -Force
  } finally {
    Remove-Item -LiteralPath $exe -ErrorAction SilentlyContinue
  }
  return
}

if ($Archive) {
  $PackageName = [IO.Path]::GetFileNameWithoutExtension($Archive)
}
if ($PackageName -cnotmatch '^tailconnect_v?([0-9]+\.[0-9]+\.[0-9]+(?:-[a-zA-Z0-9.-]+)?)_windows_(amd64|arm64)$') {
  throw 'Expected tailconnect_<version>_windows_<amd64|arm64>.zip.'
}
$version = $Matches[1]
$required = @(
  'tailassist-desktop.exe', 'tailassist-agent.exe', 'tailassist-updater.exe',
  'tailassist-windows-service.exe', 'Install-RemoteUnlock.ps1', 'Install-VirtualDisplay.ps1',
  'Install-TailAssist.ps1'
)
$assets = @('LICENSE', 'README.md', 'tailassist.ico', 'tailassist-desktop.exe.manifest')
$allowed = $required + $assets + @('tailassist-win-capture.exe', 'ffmpeg.exe')
$zip = "$PackageName.zip"
$setup = "$PackageName-setup.exe"
$work = Join-Path ([IO.Path]::GetTempPath()) ("tailconnect-sign-" + [guid]::NewGuid())
[void][IO.Directory]::CreateDirectory($work)
try {
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  if ($Archive) {
    $inputCopy = Join-Path $work 'unsigned.zip'
    Copy-Item -LiteralPath $Archive -Destination $inputCopy
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath $inputCopy).Hash -ne $ArchiveSHA256) {
      throw 'Intermediate ZIP differs from the trusted build digest.'
    }
    $StageDirectory = Join-Path $work 'payload'
    [void][IO.Directory]::CreateDirectory($StageDirectory)
    $reader = [IO.Compression.ZipFile]::OpenRead($inputCopy)
    try {
      foreach ($entry in $reader.Entries) {
        # Exact, flat filenames only. ExtractToFile also rejects duplicates.
        if ($entry.FullName -cnotin $allowed) { throw "Unexpected ZIP entry $($entry.FullName)" }
        [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, (Join-Path $StageDirectory $entry.FullName))
      }
    } finally {
      $reader.Dispose()
    }
  } else {
    $StageDirectory = (Resolve-Path -LiteralPath $StageDirectory).ProviderPath
  }
  $files = @(Get-ChildItem -Force -LiteralPath $StageDirectory)
  foreach ($file in $files) {
    if ($file.PSIsContainer -or ($file.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
        $file.Name -cnotin $allowed -or !$file.Length) { throw "Unexpected payload item $($file.Name)" }
  }
  foreach ($name in ($required + $assets)) {
    if ($name -cnotin $files.Name) { throw "Missing payload item $name" }
  }
  if ('ffmpeg.exe' -cin $files.Name) {
    $ffmpeg = Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $StageDirectory 'ffmpeg.exe')
    if ($ffmpeg.Hash -ne $env:WINDOWS_FFMPEG_SHA256) {
      throw 'Set WINDOWS_FFMPEG_SHA256 to the independently verified ffmpeg.exe digest.'
    }
  }
  if ('tailassist-win-capture.exe' -cin $files.Name) { $required += 'tailassist-win-capture.exe' }

  Assert-SigningIdentity
  $compiler = (Get-Command makensis.exe -CommandType Application).Source
  $installer = Join-Path $PSScriptRoot '..\apps\desktop\build\windows\installer.nsi'
  $setupPath = Join-Path $work $setup
  foreach ($name in $required) {
    Protect-TailConnectFile (Join-Path $StageDirectory $name)
  }

  # Compile only from the verified payload. NSIS calls this script again to
  # sign its temporary uninstaller before embedding it in the installer.
  & $compiler /V2 "/DAPP_VERSION=$version" "/DSTAGE_DIR=$StageDirectory" "/DOUT_FILE=$setupPath" "/DTAILCONNECT_SIGN_SCRIPT=$PSCommandPath" $installer
  if ($LASTEXITCODE -ne 0) { throw 'NSIS packaging or uninstaller signing failed.' }
  Protect-TailConnectFile $setupPath
  [IO.Compression.ZipFile]::CreateFromDirectory($StageDirectory, (Join-Path $work $zip))

  # Nothing reaches the destination until every signature has been verified.
  New-Item -ItemType Directory -Path $OutputDirectory -Force | Out-Null
  foreach ($name in @($zip, $setup)) {
    Copy-Item -LiteralPath (Join-Path $work $name) -Destination (Join-Path $OutputDirectory $name) -Force
  }
  Write-Host "Signed and verified $zip and $setup in $OutputDirectory"
} finally {
  Remove-Item -LiteralPath $work -Force -Recurse
}
