import { describe, expect, test } from 'bun:test';
import {
  canRequestNativeFullscreen,
  exitNativeFullscreen,
  nativeFullscreenElement,
  requestNativeFullscreen,
  toggleFullscreen,
  windowFillsScreen,
} from './fullscreen';

const el = {} as Element;

describe('fullscreen', () => {
  test('reads the standard and the WebKit fullscreen element', () => {
    expect(nativeFullscreenElement({})).toBeNull();
    expect(nativeFullscreenElement({ fullscreenElement: el })).toBe(el);
    expect(nativeFullscreenElement({ webkitFullscreenElement: el })).toBe(el);
  });

  test('knows when an element cannot go fullscreen', () => {
    expect(canRequestNativeFullscreen(null)).toBe(false);
    expect(canRequestNativeFullscreen({})).toBe(false);
    expect(canRequestNativeFullscreen({ requestFullscreen: async () => {} })).toBe(true);
    expect(canRequestNativeFullscreen({ webkitRequestFullscreen: () => {} })).toBe(true);
  });

  test('uses the WebKit method when the standard one is missing', async () => {
    let called = 0;
    const ok = await requestNativeFullscreen({
      webkitRequestFullscreen: () => {
        called += 1;
      },
    });
    expect(ok).toBe(true);
    expect(called).toBe(1);
  });

  test('reports a refusal instead of throwing', async () => {
    const ok = await requestNativeFullscreen({
      requestFullscreen: async () => {
        throw new TypeError('not allowed');
      },
    });
    expect(ok).toBe(false);
  });

  test('falls back to immersive when the embedder has no fullscreen', async () => {
    // An embedded WebKit view without element fullscreen: no method at all.
    expect(await toggleFullscreen('off', {}, {})).toBe('immersive');
    expect(await toggleFullscreen('immersive', {}, {})).toBe('off');
  });

  test('falls back to immersive when the browser refuses', async () => {
    const target = {
      requestFullscreen: async () => {
        throw new Error('denied');
      },
    };
    expect(await toggleFullscreen('off', target, {})).toBe('immersive');
  });

  test('enters and leaves browser fullscreen', async () => {
    const doc: { fullscreenElement: Element | null; exitFullscreen: () => Promise<void> } = {
      fullscreenElement: null,
      exitFullscreen: async () => {
        doc.fullscreenElement = null;
      },
    };
    const target = {
      requestFullscreen: async () => {
        doc.fullscreenElement = el;
      },
    };
    expect(await toggleFullscreen('off', target, doc)).toBe('native');
    expect(doc.fullscreenElement).toBe(el);
    expect(await toggleFullscreen('native', target, doc)).toBe('off');
    expect(doc.fullscreenElement).toBeNull();
  });

  test('leaves browser fullscreen even when the state was lost', async () => {
    let exits = 0;
    const doc = {
      fullscreenElement: el,
      exitFullscreen: async () => {
        exits += 1;
      },
    };
    expect(await toggleFullscreen('off', { requestFullscreen: async () => {} }, doc)).toBe('off');
    expect(exits).toBe(1);
  });

  test('does nothing without a stage', async () => {
    expect(await toggleFullscreen('off', null, {})).toBe('off');
    expect(await exitNativeFullscreen({})).toBe(false);
  });
});

describe('window already fills the screen', () => {
  const screen = { width: 1920, height: 1080 };

  test('recognises native window full screen but not a maximized window', () => {
    expect(windowFillsScreen({ innerWidth: 1920, innerHeight: 1080, screen })).toBe(true);
    // A zoomed-out browser can report more CSS pixels than the display.
    expect(windowFillsScreen({ innerWidth: 2400, innerHeight: 1270, screen })).toBe(false);
    // Windows maximized: the taskbar and title bar keep it shorter.
    expect(windowFillsScreen({ innerWidth: 1920, innerHeight: 1009, screen })).toBe(false);
    expect(
      windowFillsScreen({ innerWidth: 800, innerHeight: 600, screen, displayModeFullscreen: true }),
    ).toBe(true);
    expect(
      windowFillsScreen({ innerWidth: 1920, innerHeight: 1080, screen: { width: 0, height: 0 } }),
    ).toBe(false);
    expect(windowFillsScreen(null)).toBe(false);
  });

  test('uses immersive instead of a second fullscreen layer', async () => {
    let requested = 0;
    const target = {
      requestFullscreen: async () => {
        requested += 1;
      },
    };
    expect(await toggleFullscreen('off', target, {}, { windowFillsScreen: true })).toBe(
      'immersive',
    );
    expect(requested).toBe(0);
    expect(await toggleFullscreen('immersive', target, {}, { windowFillsScreen: true })).toBe(
      'off',
    );
    expect(await toggleFullscreen('off', target, {}, { windowFillsScreen: false })).toBe('native');
    expect(requested).toBe(1);
  });
});
