<#
Builds a static libopus for tailassist-win-capture.exe. Run inside a Visual
Studio x64 developer environment (vcvars64.bat), as the CI and release jobs do:
  pwsh -NoProfile -File scripts\build-windows-opus.ps1 -Prefix build\opus
Then compile the helper with /I build\opus\include\opus and link
build\opus\lib\opus.lib.

The tarball is the official Xiph release. Its SHA-256 is pinned from
https://downloads.xiph.org/releases/opus/SHA256SUMS.txt, so a changed file
fails the build. libopus is BSD-3-Clause, see LICENSES/libopus-BSD-3-Clause.txt.
#>
[CmdletBinding()]
param(
  [Parameter(Mandatory)][string]$Prefix
)

$ErrorActionPreference = 'Stop'
$version = '1.5.2'
$sha256 = '65c1d2f78b9f2fb20082c38cbe47c951ad5839345876e46941612ee87f9a7ce1'
$url = "https://downloads.xiph.org/releases/opus/opus-$version.tar.gz"

$Prefix = [IO.Path]::GetFullPath($Prefix)
$work = Join-Path $Prefix '.work'
if (Test-Path -LiteralPath $work) { Remove-Item -Recurse -Force -LiteralPath $work }
# Downloads and their extracted tree get their own empty folders.
$download = Join-Path $work 'download'
$source = Join-Path $work 'source'
$build = Join-Path $work 'build'
foreach ($dir in $download, $source, $build) { [void][IO.Directory]::CreateDirectory($dir) }

$tarball = Join-Path $download "opus-$version.tar.gz"
Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $tarball
$actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $tarball).Hash
if ($actual -ne $sha256) { throw "opus-$version.tar.gz has SHA-256 $actual, expected $sha256" }
# System32 tar: a Git for Windows tar earlier on PATH would read D: as a host.
& "$env:SystemRoot\System32\tar.exe" -xzf $tarball -C $source
if ($LASTEXITCODE) { throw 'Could not extract libopus.' }
$tree = Join-Path $source "opus-$version"

# The helper is compiled with plain cl, which means the static CRT (/MT).
# libopus must match or the link fails on mixed runtimes. OPUS_STATIC_RUNTIME
# selects it in libopus's own CMakeLists; CMP0091 lets the variable apply.
$generator = if (Get-Command ninja -ErrorAction SilentlyContinue) { 'Ninja' } else { 'NMake Makefiles' }
cmake -S $tree -B $build -G $generator `
  -DCMAKE_BUILD_TYPE=Release `
  -DCMAKE_POLICY_DEFAULT_CMP0091=NEW `
  -DCMAKE_MSVC_RUNTIME_LIBRARY=MultiThreaded `
  -DOPUS_STATIC_RUNTIME=ON `
  -DBUILD_SHARED_LIBS=OFF `
  -DOPUS_BUILD_SHARED_LIBRARY=OFF `
  -DOPUS_BUILD_PROGRAMS=OFF `
  -DOPUS_BUILD_TESTING=OFF `
  -DOPUS_INSTALL_PKG_CONFIG_MODULE=OFF `
  -DOPUS_INSTALL_CMAKE_CONFIG_MODULE=OFF `
  "-DCMAKE_INSTALL_PREFIX=$Prefix"
if ($LASTEXITCODE) { throw 'libopus configure failed.' }
cmake --build $build --config Release
if ($LASTEXITCODE) { throw 'libopus build failed.' }
cmake --install $build --config Release
if ($LASTEXITCODE) { throw 'libopus install failed.' }

$lib = Join-Path $Prefix 'lib\opus.lib'
if (!(Test-Path -LiteralPath (Join-Path $Prefix 'include\opus\opus.h')) -or !(Test-Path -LiteralPath $lib)) {
  throw "libopus install is incomplete under $Prefix"
}
# Fail here, not at link time, if the CRT is the DLL one.
$directives = dumpbin /nologo /directives $lib | Out-String
if ($directives -match '(?i)MSVCRT' -or $directives -notmatch '(?i)LIBCMT') {
  throw 'libopus was not built against the static C runtime (/MT).'
}
Remove-Item -Recurse -Force -LiteralPath $work
Write-Host "libopus $version installed in $Prefix"
