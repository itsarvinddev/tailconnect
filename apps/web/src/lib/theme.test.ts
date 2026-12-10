import { describe, expect, test } from 'bun:test';
import { resolveTheme } from './theme';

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
