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

export function filename(version: string, suffix: string) {
  return `tailconnect_${version}_${suffix}`;
}
