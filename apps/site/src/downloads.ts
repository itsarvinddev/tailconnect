export const repositoryUrl = 'https://github.com/itsarvinddev/tailconnect';
export const releasesUrl = `${repositoryUrl}/releases`;

// Release tags look like v0.2.21 or v0.2.21-beta.5.
export const versionPattern = /^v?\d+\.\d+\.\d+(?:-[\w.-]+)?$/;

export const platforms = [
  {
    name: 'macOS',
    details: 'Apple silicon and Intel · macOS 13+',
    files: [['darwin_universal.dmg', 'Universal', 'DMG']],
  },
  {
    name: 'Windows',
    details: 'Choose your processor',
    files: [
      ['windows_amd64-setup.exe', 'Intel / AMD', 'EXE'],
      ['windows_arm64-setup.exe', 'ARM64', 'EXE'],
    ],
  },
  {
    name: 'Linux',
    details: 'Debian and Ubuntu',
    files: [
      ['linux_amd64.deb', 'Intel / AMD', 'DEB'],
      ['linux_arm64.deb', 'ARM64', 'DEB'],
    ],
  },
] as const;

export const archives = [
  ['darwin_universal.app.tar.gz', 'macOS Universal'],
  ['windows_amd64.zip', 'Windows x64'],
  ['windows_arm64.zip', 'Windows ARM64'],
  ['linux_amd64.tar.gz', 'Linux x64'],
  ['linux_arm64.tar.gz', 'Linux ARM64'],
] as const;

export function releaseTag(version: string) {
  if (!versionPattern.test(version)) throw new Error(`Invalid release version: ${version}`);
  return version.startsWith('v') ? version : `v${version}`;
}

// Release files carry the full tag, e.g. tailconnect_v0.2.21_linux_amd64.deb.
export function filename(version: string, suffix: string) {
  return `tailconnect_${releaseTag(version)}_${suffix}`;
}

export function releaseAsset(version: string, name: string) {
  return `${releasesUrl}/download/${releaseTag(version)}/${name}`;
}

export function releasePage(version: string) {
  return `${releasesUrl}/tag/${releaseTag(version)}`;
}

export function sourceArchive(version: string) {
  return `${repositoryUrl}/archive/refs/tags/${releaseTag(version)}.tar.gz`;
}
