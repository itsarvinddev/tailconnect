import { describe, expect, test } from 'bun:test';
import { DEFAULT_PALETTE, PALETTE_SWATCHES, PALETTES, parsePalette, resolveTheme } from './theme';

describe('theme resolution', () => {
  test('explicit dark overrides light system preference', () => {
    expect(resolveTheme('dark', false)).toBe('dark');
    expect(resolveTheme('dark', true)).toBe('dark');
  });

  test('explicit light overrides dark system preference', () => {
    expect(resolveTheme('light', true)).toBe('light');
    expect(resolveTheme('light', false)).toBe('light');
  });

  test('system follows OS preference cleanly', () => {
    expect(resolveTheme('system', true)).toBe('dark');
    expect(resolveTheme('system', false)).toBe('light');
  });
});

describe('colour themes', () => {
  test('a stored name is used only when it is a known colour theme', () => {
    expect(parsePalette('dusk')).toBe('dusk');
    expect(parsePalette('paper-crane')).toBe('paper-crane');
    expect(parsePalette('neon')).toBe(DEFAULT_PALETTE);
    expect(parsePalette(null)).toBe(DEFAULT_PALETTE);
    expect(parsePalette('__proto__')).toBe(DEFAULT_PALETTE);
  });

  test('every colour theme has swatches for both modes', () => {
    for (const palette of PALETTES) {
      expect(PALETTE_SWATCHES[palette].dark.accent).toMatch(/^#[0-9A-F]{6}$/);
      expect(PALETTE_SWATCHES[palette].light.ground).toMatch(/^#[0-9A-F]{6}$/);
    }
  });
});
