import { describe, expect, test } from 'bun:test';
import mark from '../components/pointer-t.json';
import {
  DEFAULT_PALETTE,
  PALETTES,
  type Palette,
  parsePalette,
  type ResolvedTheme,
  resolveTheme,
} from './theme';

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
    expect(DEFAULT_PALETTE).toBe('pointer-t');
    for (const palette of PALETTES) expect(parsePalette(palette)).toBe(palette);
    expect(parsePalette('neon')).toBe(DEFAULT_PALETTE);
    expect(parsePalette(null)).toBe(DEFAULT_PALETTE);
    expect(parsePalette('__proto__')).toBe(DEFAULT_PALETTE);
  });

  const css = Bun.file(new URL('../index.css', import.meta.url)).text();
  const html = Bun.file(new URL('../../index.html', import.meta.url)).text();

  async function tokens(palette: Palette, theme: ResolvedTheme) {
    const scope = palette === DEFAULT_PALETTE ? '' : `[data-palette="${palette}"]`;
    const rule = (await css).split(`${scope}[data-theme="${theme}"] {`)[1]?.split('}')[0];
    if (!rule) throw new Error(`Missing ${palette} ${theme} colours`);
    return Object.fromEntries(
      [...rule.matchAll(/--([\w-]+):\s*(#[a-fA-F0-9]{6});/g)].map(([, key, hex]) => [
        key,
        hex.toUpperCase(),
      ]),
    );
  }

  test('the default uses the Pointer T artwork colours', async () => {
    const light = await tokens(DEFAULT_PALETTE, 'light');
    const dark = await tokens(DEFAULT_PALETTE, 'dark');
    expect(light['logo-letter-start']).toBe(mark.light.letter[0]);
    expect(light.accent).toBe(mark.light.letter[1]);
    expect(light['accent-hover']).toBe(mark.light.letter[2]);
    expect(light['logo-pointer-start']).toBe(mark.light.pointer[0]);
    expect(light['ink-primary']).toBe(mark.light.pointer[1]);
    expect(dark['logo-letter-start']).toBe(mark.dark.letter[0]);
    expect(dark['ink-primary']).toBe(mark.dark.letter[1]);
    expect(dark['logo-letter-end']).toBe(mark.dark.letter[2]);
    expect(dark.accent).toBe(mark.dark.pointer[1]);
    expect(dark['accent-hover']).toBe(mark.dark.pointer[0]);
  });

  test('the letter and cursor stay visible on every palette rail', async () => {
    for (const palette of PALETTES) {
      for (const mode of ['light', 'dark'] as const) {
        const colors = await tokens(palette, mode);
        for (const role of ['accent', 'ink-primary']) {
          expect(
            contrast(colors[role], colors['bg-rail']),
            `${palette} ${mode} ${role}`,
          ).toBeGreaterThanOrEqual(3);
        }
      }
    }
  });

  test('every preview has both modes and matches the startup window colours', async () => {
    const page = await html;
    expect(page).toContain(`? stored : '${DEFAULT_PALETTE}'`);
    for (const palette of PALETTES) {
      const modes = await Promise.all([tokens(palette, 'dark'), tokens(palette, 'light')]);
      for (const colors of modes) {
        expect(colors.accent).toBeDefined();
        expect(colors['bg-canvas']).toBeDefined();
        expect(colors['theme-color']).toBe(colors['bg-rail']);
      }
      const [dark, light] = modes;
      expect(page.replaceAll("'", '')).toContain(
        `${palette}: [${dark['bg-rail']}, ${light['bg-rail']}]`,
      );
    }
  });

  test('default text, statuses and buttons meet 4.5:1 contrast in both modes', async () => {
    for (const mode of ['light', 'dark'] as const) {
      const colors = await tokens(DEFAULT_PALETTE, mode);
      function check(text: string, background: string) {
        const ratio = contrast(colors[text], colors[background]);
        expect(ratio, `${mode} ${text} on ${background}`).toBeGreaterThanOrEqual(4.5);
      }
      for (const bg of ['bg-canvas', 'bg-rail', 'bg-surface', 'bg-inset']) {
        for (const text of [
          'ink-primary',
          'ink-secondary',
          'ink-muted',
          'accent-text',
          'status-live-text',
          'status-warn-text',
          'status-danger-text',
        ]) {
          check(text, bg);
        }
      }
      check('accent-ink', 'accent');
      check('accent-ink', 'accent-hover');
      check('status-danger-ink', 'status-danger');
    }
  });
});

function contrast(foreground: string, background: string) {
  const a = luminance(foreground);
  const b = luminance(background);
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
}

function luminance(hex: string) {
  const linear = (offset: number) => {
    const value = Number.parseInt(hex.slice(offset, offset + 2), 16) / 255;
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * linear(1) + 0.7152 * linear(3) + 0.0722 * linear(5);
}
