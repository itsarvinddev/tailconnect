import { describe, expect, test } from 'bun:test';
import { combosFor, type HostPlatform, hostPlatformFromOS, modifierLabel } from './keyLabels';

const MODS = ['ctrl', 'alt', 'shift', 'meta'] as const;

function labels(platform: HostPlatform): string[] {
  return MODS.map((mod) => modifierLabel(mod, platform));
}

describe('hostPlatformFromOS', () => {
  test('recognises engine and tailnet OS names', () => {
    expect(hostPlatformFromOS('darwin/arm64')).toBe('darwin');
    expect(hostPlatformFromOS('macOS')).toBe('darwin');
    expect(hostPlatformFromOS('windows/amd64')).toBe('windows');
    expect(hostPlatformFromOS('Windows')).toBe('windows');
    expect(hostPlatformFromOS('linux/amd64')).toBe('linux');
    expect(hostPlatformFromOS('linux')).toBe('linux');
  });

  test('falls back to unknown', () => {
    expect(hostPlatformFromOS(undefined)).toBe('unknown');
    expect(hostPlatformFromOS('')).toBe('unknown');
    expect(hostPlatformFromOS('iOS')).toBe('unknown');
  });
});

describe('key bar labels', () => {
  test('a Mac host gets symbol modifiers and Command shortcuts', () => {
    expect(labels('darwin')).toEqual(['⌃', '⌥', '⇧', '⌘']);
    const combos = combosFor('darwin').map((c) => c.label);
    expect(combos).toContain('⌘C');
    expect(combos).toContain('⌘V');
    expect(combosFor('darwin').every((c) => c.mods.includes('meta'))).toBe(true);
  });

  test('a Windows host gets Ctrl/Alt/Shift/Win', () => {
    expect(labels('windows')).toEqual(['Ctrl', 'Alt', 'Shift', 'Win']);
    expect(combosFor('windows').map((c) => c.label)).toContain('Ctrl+C');
  });

  test('a Linux host gets Ctrl/Alt/Shift/Super', () => {
    expect(labels('linux')).toEqual(['Ctrl', 'Alt', 'Shift', 'Super']);
    expect(combosFor('linux').map((c) => c.label)).toContain('Ctrl+V');
  });
});
