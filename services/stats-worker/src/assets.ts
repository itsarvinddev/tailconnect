import type { DownloadFormat } from './types';

export const UPDATE_MANIFEST_ASSET = 'update-manifest.json';

export const INSTALLER_SUFFIX_RE =
  /^(darwin|windows|linux)_(amd64|arm64|universal)(-setup\.exe|\.dmg|\.zip|\.app\.tar\.gz|\.deb|\.rpm|\.pkg\.tar\.zst|\.AppImage|\.tar\.gz)$/;

const ASSET_RE =
  /^(?:tailconnect|tailassist)_[^_]+_((?:darwin|windows|linux)_(?:amd64|arm64|universal)(?:-setup\.exe|\.dmg|\.zip|\.app\.tar\.gz|\.deb|\.rpm|\.pkg\.tar\.zst|\.AppImage|\.tar\.gz))$/;

const FORMATS: Record<string, DownloadFormat> = {
  '-setup.exe': 'setup_exe',
  '.dmg': 'dmg',
  '.zip': 'zip',
  '.app.tar.gz': 'app_tar_gz',
  '.deb': 'deb',
  '.rpm': 'rpm',
  '.pkg.tar.zst': 'pacman',
  '.AppImage': 'appimage',
  '.tar.gz': 'tar_gz',
};

export interface InstallerAsset {
  os: 'macos' | 'windows' | 'linux';
  arch: 'amd64' | 'arm64' | 'universal';
  format: DownloadFormat;
}

export function classifyInstallerSuffix(suffix: string): InstallerAsset | null {
  const m = INSTALLER_SUFFIX_RE.exec(suffix);
  if (!m) return null;
  const format = FORMATS[m[3] ?? ''];
  if (!format) return null;
  return {
    os: m[1] === 'darwin' ? 'macos' : (m[1] as 'windows' | 'linux'),
    arch: m[2] as InstallerAsset['arch'],
    format,
  };
}

export function classifyReleaseAsset(name: string): InstallerAsset | null {
  const m = ASSET_RE.exec(name);
  return m?.[1] ? classifyInstallerSuffix(m[1]) : null;
}
