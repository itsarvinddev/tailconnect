# Run with pwsh -NoProfile -File scripts/windows-signing.test.ps1.
# Synthetic files only. Signing and Windows trust lookups are stubbed below.
$ErrorActionPreference = 'Stop'
$signer = Join-Path $PSScriptRoot 'sign-windows.ps1'
$work = Join-Path ([IO.Path]::GetTempPath()) ("tailconnect-test-" + [guid]::NewGuid())
$archive = Join-Path $work 'tailconnect_v0.1.0-test_windows_amd64.zip'
$output = Join-Path $work 'output'
$saved = @{}
foreach ($key in @('OS', 'WINDOWS_SIGN_THUMBPRINT', 'WINDOWS_TIMESTAMP_URL', 'WINDOWS_FFMPEG_SHA256')) {
  $saved[$key] = [Environment]::GetEnvironmentVariable($key)
}

function Assert-Rejected([scriptblock]$Operation, [string]$Pattern) {
  try { & $Operation } catch {
    if ($_.Exception.Message -notmatch $Pattern) { throw }
    if (Test-Path -LiteralPath $output) { throw 'Failed signing produced release files.' }
    return
  }
  throw "Expected rejection matching $Pattern"
}

function Test-Archive([string[]]$Names, [string]$Pattern, [string]$Digest) {
  $writer = [IO.Compression.ZipFile]::Open($archive, 'Create')
  try {
    foreach ($name in $Names) {
      $stream = $writer.CreateEntry($name).Open()
      $stream.WriteByte(42)
      $stream.Dispose()
    }
  } finally {
    $writer.Dispose()
  }
  if (!$Digest) { $Digest = (Get-FileHash -Algorithm SHA256 -LiteralPath $archive).Hash }
  Assert-Rejected { & $signer -Archive $archive -ArchiveSHA256 $Digest -OutputDirectory $output } $Pattern
  Remove-Item -LiteralPath $archive
}

[void][IO.Directory]::CreateDirectory($work)
try {
  Add-Type -AssemblyName System.IO.Compression.FileSystem
  $env:WINDOWS_TIMESTAMP_URL = 'https://timestamp.invalid'
  $env:WINDOWS_FFMPEG_SHA256 = ''
  $env:WINDOWS_SIGN_THUMBPRINT = ''
  Test-Archive @('LICENSE') 'WINDOWS_SIGN_THUMBPRINT'
  $env:WINDOWS_SIGN_THUMBPRINT = 'b' * 40
  Test-Archive @('LICENSE') 'trusted build digest' ('0' * 64)
  Test-Archive @('../extra.exe') 'Unexpected ZIP entry'
  Test-Archive @('extra.exe') 'Unexpected ZIP entry'
  Test-Archive @('LICENSE') 'Missing payload item'
  $names = @(
    'tailassist-desktop.exe', 'tailassist-agent.exe', 'tailassist-updater.exe',
    'tailassist-windows-service.exe', 'Install-RemoteUnlock.ps1', 'Install-VirtualDisplay.ps1',
    'Install-TailAssist.ps1', 'LICENSE', 'README.md', 'tailassist.ico', 'tailassist-desktop.exe.manifest'
  )
  Test-Archive ($names + 'ffmpeg.exe') 'WINDOWS_FFMPEG_SHA256'

  $env:OS = 'Windows_NT'
  function Get-Item([string]$LiteralPath) {
    if ($LiteralPath -ne "Cert:\CurrentUser\My\$env:WINDOWS_SIGN_THUMBPRINT") { throw 'Wrong certificate' }
    @{HasPrivateKey=$true; Subject='Test'; Issuer='Test CA'; NotBefore=(Get-Date).AddDays(-1); NotAfter=(Get-Date).AddDays(1)}
  }
  function signtool.exe {
    if ($args[0] -eq 'sign') {
      if (($args -join ' ') -notlike '* /fd SHA256 /tr https://timestamp.invalid /td SHA256 *') { throw 'Missing timestamp flags' }
      Add-Content -LiteralPath $args[-1] -Value 'test signature'
    } elseif (($args -join ' ') -notlike 'verify /pa /all /tw *') { throw 'Missing trust checks' }
    $global:LASTEXITCODE = 0
  }
  function Get-AuthenticodeSignature([string]$LiteralPath) {
    if (!(Select-String -LiteralPath $LiteralPath -Quiet 'test signature')) { throw 'Missing signature' }
    @{Status='Valid'; TimeStamperCertificate=$timestamped; SignerCertificate=@{Thumbprint=$identity}}
  }
  $uninstaller = Join-Path $work 'uninstall.tmp'
  Set-Content -LiteralPath $uninstaller -Value 'fixture'
  $run = { & $signer -Uninstaller $uninstaller }
  $identity = $env:WINDOWS_SIGN_THUMBPRINT
  $timestamped = $false
  Assert-Rejected $run 'untimestamped'
  $timestamped = $true
  $identity = 'a' * 40
  Assert-Rejected $run 'unexpected signature'
  if ((Get-Content -LiteralPath $uninstaller) -ne 'fixture') { throw 'Rejected file was replaced' }
  $identity = $env:WINDOWS_SIGN_THUMBPRINT
  & $run
  if (!(Select-String -LiteralPath $uninstaller -Quiet 'test signature')) { throw 'Verified file was discarded' }
  Write-Host 'Windows signing checks passed.'
} finally {
  Remove-Item -LiteralPath $work -Recurse -Force
  foreach ($key in $saved.Keys) { [Environment]::SetEnvironmentVariable($key, $saved[$key]) }
}
