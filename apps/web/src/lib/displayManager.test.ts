import { describe, expect, test } from 'bun:test';
import {
  displayManager,
  displayModeKey,
  matchingDisplayMode,
  viewerDisplayMode,
  viewerMatchMode,
} from './displayManager';

test('preparation and recovery post distinct host approvals without starting a share', async () => {
  const original = globalThis.fetch;
  const requests: unknown[] = [];
  try {
    Object.defineProperty(globalThis, 'fetch', {
      configurable: true,
      writable: true,
      value: async (path: string, init: RequestInit) => {
        requests.push([path, init.method, JSON.parse(String(init.body))]);
        return Response.json({ id: '7', virtual: true, capture_id: 'cg-7-912' });
      },
    });
    expect((await displayManager.prepare()).capture_id).toBe('cg-7-912');
    expect((await displayManager.recover()).capture_id).toBe('cg-7-912');
    expect(requests).toEqual([
      ['/api/displays/prepare', 'POST', { approve: true }],
      ['/api/displays/recover', 'POST', { approve: true }],
    ]);
  } finally {
    globalThis.fetch = original;
  }
});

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

describe('viewerMatchMode', () => {
  test('macOS hosts get CSS pixels with HiDPI from devicePixelRatio 1.5', () => {
    expect(viewerMatchMode('darwin/arm64', 1512, 982, 2)).toEqual({
      width: 1512,
      height: 982,
      scale: 2,
      refresh_hz: 60,
    });
    expect(viewerMatchMode('darwin/amd64', 1440, 900, 1.5).scale).toBe(2);
    expect(viewerMatchMode('darwin/amd64', 1440, 900, 1.25).scale).toBe(1);
  });
  test('Windows hosts get physical pixels at 1x', () => {
    expect(viewerMatchMode('windows/amd64', 1536, 864, 1.25)).toEqual({
      width: 1920,
      height: 1080,
      scale: 1,
      refresh_hz: 60,
    });
    expect(viewerMatchMode('windows/arm64', 1512, 982, 2)).toMatchObject({
      width: 3024,
      height: 1964,
      scale: 1,
    });
  });
  test('Linux hosts get physical pixels at 1x like their advertised modes', () => {
    expect(viewerMatchMode('linux/amd64', 1280, 800, 2)).toMatchObject({
      width: 2560,
      height: 1600,
      scale: 1,
    });
  });
  test('an unusable pixel ratio counts as 1', () => {
    expect(viewerMatchMode('windows/amd64', 1920, 1080, Number.NaN)).toMatchObject({
      width: 1920,
      height: 1080,
      scale: 1,
    });
  });
});
