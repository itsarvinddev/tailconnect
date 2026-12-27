export const repositoryUrl = 'https://github.com/itsarvinddev/tailconnect';
export const releasesUrl = `${repositoryUrl}/releases`;

export const versionPattern = /^v?\d+\.\d+\.\d+(?:-[\w.-]+)?$/;

export type Os = 'macos' | 'windows' | 'linux';
export type Arch = 'arm64' | 'amd64';
export type LinuxFormat = 'deb' | 'rpm' | 'pkg.tar.zst' | 'AppImage';

export interface Installer {
  suffix: string;
  label: string;
  format: string;
}

export interface Platform {
  os: Os;
  name: string;
  details: string;
  installers: readonly Installer[];
  others: readonly (readonly [suffix: string, label: string])[];
}

export const platforms: readonly Platform[] = [
  {
    os: 'macos',
    name: 'macOS',
    details: 'macOS 13 or later',
    installers: [
      { suffix: 'darwin_arm64.dmg', label: 'Apple silicon', format: 'DMG' },
      { suffix: 'darwin_amd64.dmg', label: 'Intel', format: 'DMG' },
    ],
    others: [
      ['darwin_arm64.zip', 'Apple silicon ZIP'],
      ['darwin_amd64.zip', 'Intel ZIP'],
    ],
  },
  {
    os: 'windows',
    name: 'Windows',
    details: '64-bit Windows',
    installers: [
      { suffix: 'windows_amd64-setup.exe', label: 'Intel / AMD', format: 'EXE' },
      { suffix: 'windows_arm64-setup.exe', label: 'Arm', format: 'EXE' },
    ],
    others: [
      ['windows_amd64.zip', 'Portable ZIP (x64)'],
      ['windows_arm64.zip', 'Portable ZIP (Arm)'],
    ],
  },
  {
    os: 'linux',
    name: 'Linux',
    details: 'Intel / AMD (x64) · Wayland or X11',
    installers: [
      { suffix: 'linux_amd64.deb', label: 'Ubuntu, Debian', format: 'DEB' },
      { suffix: 'linux_amd64.rpm', label: 'Fedora, openSUSE', format: 'RPM' },
      { suffix: 'linux_amd64.pkg.tar.zst', label: 'Arch, Omarchy, Manjaro', format: 'pacman' },
      { suffix: 'linux_amd64.AppImage', label: 'Other distributions', format: 'AppImage' },
    ],
    others: [
      ['linux_arm64.deb', 'Arm DEB'],
      ['linux_arm64.rpm', 'Arm RPM'],
      ['linux_arm64.pkg.tar.zst', 'Arm pacman package'],
      ['linux_arm64.AppImage', 'Arm AppImage'],
      ['linux_amd64.tar.gz', 'x64 tar.gz'],
      ['linux_arm64.tar.gz', 'Arm tar.gz'],
    ],
  },
];

export function releaseTag(version: string) {
  if (!versionPattern.test(version)) throw new Error(`Invalid release version: ${version}`);
  return version.startsWith('v') ? version : `v${version}`;
}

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

export interface Visitor {
  os: Os | 'mobile' | 'unknown';
  arch: Arch;
  archKnown: boolean;
  linux?: LinuxFormat;
}

const rpmDistros = /fedora|red hat|rhel|centos|rocky|almalinux|opensuse|suse|mageia/i;

export function visitorFromUserAgent(ua: string, maxTouchPoints = 0): Visitor {
  const armHint = /\b(aarch64|arm64|armv8)\b/i.test(ua);
  const visitor: Visitor = { os: 'unknown', arch: armHint ? 'arm64' : 'amd64', archKnown: false };
  if (/iphone|ipad|ipod|android/i.test(ua) || (/macintosh/i.test(ua) && maxTouchPoints > 1)) {
    return { ...visitor, os: 'mobile' };
  }
  if (/windows/i.test(ua)) return { ...visitor, os: 'windows', archKnown: armHint };
  if (/macintosh|mac os x/i.test(ua)) return { os: 'macos', arch: 'arm64', archKnown: false };
  if (/linux|x11|cros/i.test(ua)) {
    const linux: LinuxFormat = rpmDistros.test(ua) ? 'rpm' : 'deb';
    return { ...visitor, os: 'linux', archKnown: armHint || /x86_64|amd64/i.test(ua), linux };
  }
  return visitor;
}

export function refineVisitor(
  visitor: Visitor,
  hints: { architecture?: string; platform?: string; renderer?: string },
): Visitor {
  const next = { ...visitor };
  if (hints.platform === 'Android') return { ...next, os: 'mobile' };
  if (hints.architecture === 'arm' || hints.architecture === 'x86') {
    next.arch = hints.architecture === 'arm' ? 'arm64' : 'amd64';
    next.archKnown = true;
  } else if (next.os === 'macos' && hints.renderer) {
    if (/apple m\d/i.test(hints.renderer)) {
      next.arch = 'arm64';
      next.archKnown = true;
    } else if (/intel|amd|radeon|nvidia/i.test(hints.renderer)) {
      next.arch = 'amd64';
      next.archKnown = true;
    }
  }
  return next;
}

export interface Recommendation {
  platform: string;
  suffix: string;
  build: string;
  alternatives: readonly { prompt: string; label: string; suffix: string }[];
}

export function recommend(visitor: Visitor): Recommendation | null {
  const { os, arch } = visitor;
  if (os === 'macos') {
    const intel = arch === 'amd64' && visitor.archKnown;
    return {
      platform: 'macOS',
      suffix: intel ? 'darwin_amd64.dmg' : 'darwin_arm64.dmg',
      build: intel ? 'Intel · DMG' : 'Apple silicon · DMG',
      alternatives: [
        intel
          ? {
              prompt: 'Mac with Apple silicon?',
              label: 'Get that build',
              suffix: 'darwin_arm64.dmg',
            }
          : { prompt: 'Mac with Intel?', label: 'Get the Intel build', suffix: 'darwin_amd64.dmg' },
      ],
    };
  }
  if (os === 'windows') {
    const onArm = arch === 'arm64';
    return {
      platform: 'Windows',
      suffix: `windows_${arch}-setup.exe`,
      build: onArm ? 'Arm · Installer' : 'Intel / AMD · Installer',
      alternatives: [
        onArm
          ? {
              prompt: 'Intel or AMD PC?',
              label: 'Get the x64 build',
              suffix: 'windows_amd64-setup.exe',
            }
          : {
              prompt: 'Windows on Arm?',
              label: 'Get the Arm build',
              suffix: 'windows_arm64-setup.exe',
            },
      ],
    };
  }
  if (os === 'linux') {
    const format = visitor.linux ?? 'deb';
    const cpu = arch === 'arm64' ? 'Arm' : 'x64';
    const names: Record<LinuxFormat, string> = {
      deb: 'DEB',
      rpm: 'RPM',
      'pkg.tar.zst': 'pacman package',
      AppImage: 'AppImage',
    };
    const prompts: Record<LinuxFormat, string> = {
      deb: 'Ubuntu or Debian?',
      rpm: 'Fedora or openSUSE?',
      'pkg.tar.zst': 'Arch or Omarchy?',
      AppImage: 'Another distribution?',
    };
    return {
      platform: 'Linux',
      suffix: `linux_${arch}.${format}`,
      build: `${names[format]} · ${cpu}`,
      alternatives: (['deb', 'rpm', 'pkg.tar.zst', 'AppImage'] as const)
        .filter((other) => other !== format)
        .map((other) => ({
          prompt: prompts[other],
          label: `Get the ${names[other]}`,
          suffix: `linux_${arch}.${other}`,
        })),
    };
  }
  return null;
}

interface UserAgentData {
  platform?: string;
  getHighEntropyValues?: (hints: string[]) => Promise<{ architecture?: string; platform?: string }>;
}

function webglRenderer() {
  try {
    const gl = document.createElement('canvas').getContext('webgl');
    if (!gl) return '';
    const info = gl.getExtension('WEBGL_debug_renderer_info');
    return String(gl.getParameter(info ? info.UNMASKED_RENDERER_WEBGL : gl.RENDERER) ?? '');
  } catch {
    return '';
  }
}

export async function detectVisitor(): Promise<Visitor> {
  const visitor = visitorFromUserAgent(navigator.userAgent, navigator.maxTouchPoints);
  const data = (navigator as Navigator & { userAgentData?: UserAgentData }).userAgentData;
  const values = data?.getHighEntropyValues
    ? await data.getHighEntropyValues(['architecture', 'platform']).catch(() => ({}))
    : {};
  const hints: { architecture?: string; platform?: string } = {
    platform: data?.platform,
    ...values,
  };
  const renderer = visitor.os === 'macos' && !hints.architecture ? webglRenderer() : '';
  return refineVisitor(visitor, { ...hints, renderer });
}
