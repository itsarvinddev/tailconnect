import { describe, expect, test } from 'bun:test';
import { displayModeKey, matchingDisplayMode, viewerDisplayMode } from './displayManager';

const modes = [
  { width: 1920, height: 1080, scale: 1, refresh_hz: 120 },
  { width: 1920, height: 1080, scale: 2, refresh_hz: 60 },
  { width: 1920, height: 1080, scale: 2, refresh_hz: 120 },
  { width: 2560, height: 1440, scale: 2, refresh_hz: 60 },
];
describe('Match my screen', () => {
  test('selects highest-rate exact logical and backing-resolution match', () => {
    expect(matchingDisplayMode(modes, 1920, 1080, 2)).toEqual(modes[2]);
    expect(matchingDisplayMode(modes, 1920, 1080, 1)).toEqual(modes[0]);
  });
  test('does not replace an unavailable mode with a different resolution or scale', () => {
    expect(matchingDisplayMode(modes, 1280, 720, 2)).toBeUndefined();
    expect(matchingDisplayMode(modes.slice(1), 1920, 1080, 1)).toBeUndefined();
    expect(matchingDisplayMode(modes, Number.NaN, 1080, 2)).toBeUndefined();
  });
  test('does not mutate advertised modes', () => {
    const before = JSON.stringify(modes);
    matchingDisplayMode(modes, 1920, 1080, 2);
    expect(JSON.stringify(modes)).toBe(before);
  });
  test('does not silently clamp a large screen to an unrelated resolution', () => {
    expect(viewerDisplayMode(5120, 1440, 1).width).toBe(5120);
  });
  test('mode keys do not depend on JSON property order', () => {
    expect(displayModeKey({ width: 1920, height: 1080, scale: 2, refresh_hz: 60 })).toBe(
      displayModeKey({ refresh_hz: 60, scale: 2, height: 1080, width: 1920 }),
    );
  });
  test('normalizes a viewer request to supported 1x or 2x scaling', () => {
    expect(viewerDisplayMode(1920, 1080, 2)).toEqual({
      width: 1920,
      height: 1080,
      scale: 2,
      refresh_hz: 60,
    });
    expect(viewerDisplayMode(1440, 900, 1.25).scale).toBe(1);
  });
});
