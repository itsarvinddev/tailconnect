import { describe, expect, test } from 'bun:test';
import {
  canRequestNativeFullscreen,
  exitNativeFullscreen,
  nativeFullscreenElement,
  requestNativeFullscreen,
  toggleFullscreen,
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
