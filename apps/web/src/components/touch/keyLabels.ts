import { t } from '../../lib/i18n';

export type ModifierId = 'ctrl' | 'alt' | 'shift' | 'meta';

export type HostPlatform = 'darwin' | 'windows' | 'linux' | 'unknown';

export interface KeyCombo {
  label: string;
  code: string;
  mods: ModifierId[];
}

/**
 * Maps a host OS string as reported by the engine (`darwin/arm64`) or by the
 * tailnet (`macOS`, `windows`, `linux`) to the key bar's label set.
 */
export function hostPlatformFromOS(os?: string | null): HostPlatform {
  const low = (os ?? '').trim().toLowerCase();
  if (!low) return 'unknown';
  // "darwin" contains "win", so macOS must be matched first.
  if (low.includes('darwin') || low.includes('macos') || low.includes('mac os') || low === 'mac') {
    return 'darwin';
  }
  if (low.startsWith('win')) return 'windows';
  if (low.includes('linux')) return 'linux';
  return 'unknown';
}

export function modifierLabel(mod: ModifierId, platform: HostPlatform): string {
  if (platform === 'darwin') {
    switch (mod) {
      case 'ctrl':
        return '⌃';
      case 'alt':
        return '⌥';
      case 'shift':
        return '⇧';
      case 'meta':
        return '⌘';
    }
  }
  if (platform === 'windows' && mod === 'meta') return 'Win';
  return t(`touch.modifiers.${mod}`);
}

export function combosFor(platform: HostPlatform): KeyCombo[] {
  if (platform === 'darwin') {
    return [
      { label: '⌘C', code: 'KeyC', mods: ['meta'] },
      { label: '⌘V', code: 'KeyV', mods: ['meta'] },
      { label: '⌘Z', code: 'KeyZ', mods: ['meta'] },
      { label: '⌘␣', code: 'Space', mods: ['meta'] },
    ];
  }
  return [
    { label: 'Ctrl+C', code: 'KeyC', mods: ['ctrl'] },
    { label: 'Ctrl+V', code: 'KeyV', mods: ['ctrl'] },
    { label: 'Ctrl+Z', code: 'KeyZ', mods: ['ctrl'] },
    { label: 'Alt+Tab', code: 'Tab', mods: ['alt'] },
  ];
}
