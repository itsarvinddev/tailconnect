import { describe, expect, test } from 'bun:test';
import {
  clampPan,
  clampScale,
  contentRect,
  IDENTITY_ZOOM,
  isZoomed,
  MAX_SCALE,
  panBy,
  toNormalizedPoint,
  toTransform,
  zoomAt,
} from './zoom';

function rect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    x: left,
    y: top,
    toJSON: () => ({}),
  };
}

const ORIGIN = { x: 500, y: 500 }; // centre of a 1000×1000 element at (0,0)

describe('clampScale', () => {
  test('bounds to [1, MAX_SCALE] and survives NaN', () => {
    expect(clampScale(0.2)).toBe(1);
    expect(clampScale(2.5)).toBe(2.5);
    expect(clampScale(99)).toBe(MAX_SCALE);
    expect(clampScale(Number.NaN)).toBe(1);
  });
});

describe('zoomAt', () => {
  test('keeps the anchored point pinned when anchor === target', () => {
    const anchor = { x: 250, y: 250 };
    const next = zoomAt(IDENTITY_ZOOM, 2, anchor, anchor, ORIGIN);
    expect(next.scale).toBe(2);
    // The element-space point under the anchor must not move on screen.
    const before = { x: (anchor.x - ORIGIN.x) / 1, y: (anchor.y - ORIGIN.y) / 1 };
    const after = { x: before.x * next.scale + next.tx, y: before.y * next.scale + next.ty };
    expect(ORIGIN.x + after.x).toBeCloseTo(anchor.x, 6);
    expect(ORIGIN.y + after.y).toBeCloseTo(anchor.y, 6);
  });

  test('zooms and pans when anchor and target differ (pinch drag)', () => {
    const next = zoomAt(IDENTITY_ZOOM, 2, { x: 400, y: 400 }, { x: 450, y: 420 }, ORIGIN);
    expect(next.scale).toBe(2);
    // Anchored element-space offset is (-100,-100); it must land on the target.
    expect(ORIGIN.x + -100 * next.scale + next.tx).toBeCloseTo(450, 6);
    expect(ORIGIN.y + -100 * next.scale + next.ty).toBeCloseTo(420, 6);
  });

  test('clamps the requested scale', () => {
    expect(zoomAt(IDENTITY_ZOOM, 100, ORIGIN, ORIGIN, ORIGIN).scale).toBe(MAX_SCALE);
  });
});

describe('panBy', () => {
  test('is a no-op while unzoomed', () => {
    expect(panBy(IDENTITY_ZOOM, 40, 40)).toEqual(IDENTITY_ZOOM);
  });

  test('accumulates while zoomed', () => {
    const zoomed = { scale: 2, tx: 10, ty: -5 };
    expect(panBy(zoomed, 15, 25)).toEqual({ scale: 2, tx: 25, ty: 20 });
  });
});

describe('clampPan', () => {
  const stage = rect(0, 0, 1000, 1000);
  const box = rect(0, 0, 1000, 1000);

  test('re-centres an unzoomed picture', () => {
    expect(clampPan({ scale: 1, tx: 300, ty: -200 }, stage, box)).toEqual({
      scale: 1,
      tx: 0,
      ty: 0,
    });
  });

  test('stops the picture being dragged past the stage edge', () => {
    // At scale 2 the picture is 2000px wide, so its centre may move ±500px.
    const clamped = clampPan({ scale: 2, tx: 9000, ty: -9000 }, stage, box);
    expect(clamped.tx).toBeCloseTo(500, 6);
    expect(clamped.ty).toBeCloseTo(-500, 6);
  });

  test('centres an axis where the zoomed picture is still smaller than the stage', () => {
    const narrowBox = rect(0, 0, 200, 1000);
    const clamped = clampPan({ scale: 2, tx: 123, ty: 0 }, stage, narrowBox);
    // 400px wide picture inside a 1000px stage → centred at x=500 → tx = 500 - 100.
    expect(clamped.tx).toBeCloseTo(400, 6);
  });
});

describe('toTransform', () => {
  test('emits an identity transform when unzoomed', () => {
    expect(toTransform(IDENTITY_ZOOM)).toBe('translate3d(0px, 0px, 0px) scale(1)');
    expect(isZoomed(IDENTITY_ZOOM)).toBe(false);
  });

  test('emits translate + scale when zoomed', () => {
    const css = toTransform({ scale: 2, tx: 12.5, ty: -3 });
    expect(css).toBe('translate3d(12.50px, -3.00px, 0px) scale(2.0000)');
  });
});

describe('contentRect', () => {
  function fakeVideo(box: DOMRect, offsetWidth: number): HTMLElement {
    return {
      getBoundingClientRect: () => box,
      offsetWidth,
    } as unknown as HTMLElement;
  }

  test('letterboxes a 16:9 picture inside a taller box', () => {
    const el = fakeVideo(rect(0, 0, 1000, 1000), 1000);
    const r = contentRect(el, 'fit', 1920, 1080);
    expect(r.width).toBe(1000);
    expect(r.height).toBeCloseTo(562.5, 3);
    expect(r.top).toBeCloseTo(218.75, 3);
  });

  test('pillarboxes a 16:9 picture inside a wider box', () => {
    const el = fakeVideo(rect(0, 0, 2000, 500), 2000);
    const r = contentRect(el, 'fit', 1920, 1080);
    expect(r.height).toBe(500);
    expect(r.width).toBeCloseTo(888.89, 2);
    expect(r.left).toBeCloseTo(555.56, 2);
  });

  test('native mode paints at intrinsic size, centred', () => {
    const el = fakeVideo(rect(0, 0, 1000, 1000), 1000);
    const r = contentRect(el, 'native', 800, 600);
    expect(r.width).toBe(800);
    expect(r.height).toBe(600);
    expect(r.left).toBe(100);
    expect(r.top).toBe(200);
  });

  test('falls back to the element box when the video has no intrinsic size', () => {
    const box = rect(10, 20, 300, 200);
    expect(contentRect(fakeVideo(box, 300), 'fit', 0, 0)).toBe(box);
  });
});

describe('toNormalizedPoint', () => {
  const r = rect(100, 100, 400, 200);

  test('maps corners and centre', () => {
    expect(toNormalizedPoint({ x: 100, y: 100 }, r)).toEqual({ x: 0, y: 0 });
    expect(toNormalizedPoint({ x: 300, y: 200 }, r)).toEqual({ x: 0.5, y: 0.5 });
    expect(toNormalizedPoint({ x: 500, y: 300 }, r)).toEqual({ x: 1, y: 1 });
  });

  test('clamps outside the picture', () => {
    expect(toNormalizedPoint({ x: 0, y: 0 }, r)).toEqual({ x: 0, y: 0 });
    expect(toNormalizedPoint({ x: 9999, y: 9999 }, r)).toEqual({ x: 1, y: 1 });
  });

  test('degrades safely on a zero-sized rect', () => {
    expect(toNormalizedPoint({ x: 5, y: 5 }, rect(0, 0, 0, 0))).toEqual({ x: 0, y: 0 });
  });
});
