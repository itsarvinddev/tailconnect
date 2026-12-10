import { describe, expect, test } from 'bun:test';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  normalizePointerInViewport,
  normalizeWheelDelta,
} from './hid';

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

describe('normalizePointerInViewport', () => {
  test('maps exact 16:9 viewport cleanly', () => {
    const r = rect(100, 50, 1280, 720);
    expect(normalizePointerInViewport(100, 50, r, 1920, 1080)).toEqual({ x: 0, y: 0 });
    expect(normalizePointerInViewport(740, 410, r, 1920, 1080)).toEqual({ x: 0.5, y: 0.5 });
    expect(normalizePointerInViewport(1380, 770, r, 1920, 1080)).toEqual({ x: 1, y: 1 });
  });

  test('compensates for letterboxing on 3440x1440 ultrawide inside 1280x800 box', () => {
    const r = rect(0, 0, 1280, 800);
    // contentHeight = 1280 / (3440/1440) = 535.81395..., contentTop = (800 - 535.81395) / 2 = 132.093
    const topBar = normalizePointerInViewport(640, 20, r, 3440, 1440);
    expect(topBar).toEqual({ x: 0.5, y: 0 });

    const center = normalizePointerInViewport(640, 400, r, 3440, 1440);
    expect(center.x).toBeCloseTo(0.5, 3);
    expect(center.y).toBeCloseTo(0.5, 3);

    const bottomBar = normalizePointerInViewport(640, 790, r, 3440, 1440);
    expect(bottomBar).toEqual({ x: 0.5, y: 1 });
  });

  test('compensates for pillarboxing on vertical display inside wide container', () => {
    const r = rect(0, 0, 1600, 900);
    // 1080x1920 inside 1600x900 -> contentWidth = 900 * (1080/1920) = 506.25, left = 546.875
    expect(normalizePointerInViewport(100, 450, r, 1080, 1920)).toEqual({ x: 0, y: 0.5 });
    expect(normalizePointerInViewport(800, 450, r, 1080, 1920)).toEqual({ x: 0.5, y: 0.5 });
    expect(normalizePointerInViewport(1500, 450, r, 1080, 1920)).toEqual({ x: 1, y: 0.5 });
  });

  test('maps linearly in native 1:1 mode when video dimensions are omitted', () => {
    const r = rect(10, 20, 1000, 500);
    expect(normalizePointerInViewport(260, 270, r, 0, 0)).toEqual({ x: 0.25, y: 0.5 });
  });
});

describe('HID scancodes, buttons, and modifiers', () => {
  test('translates standard, arrow, function, modifier, and numpad keys', () => {
    expect(browserKeyToHID('KeyA')).toBe(4);
    expect(browserKeyToHID('Enter')).toBe(40);
    expect(browserKeyToHID('Escape')).toBe(41);
    expect(browserKeyToHID('F12')).toBe(69);
    expect(browserKeyToHID('PrintScreen')).toBe(70);
    expect(browserKeyToHID('NumpadEnter')).toBe(88);
    expect(browserKeyToHID('Numpad0')).toBe(98);
    expect(browserKeyToHID('IntlBackslash')).toBe(100);
    expect(browserKeyToHID('ControlLeft')).toBe(224);
    expect(browserKeyToHID('MetaRight')).toBe(231);
    expect(browserKeyToHID('UnidentifiedKey')).toBe(0);
  });

  test('maps mouse buttons accurately', () => {
    expect(browserButtonToProtocol(0)).toBe('left');
    expect(browserButtonToProtocol(1)).toBe('middle');
    expect(browserButtonToProtocol(2)).toBe('right');
    expect(browserButtonToProtocol(3)).toBe('back');
    expect(browserButtonToProtocol(4)).toBe('forward');
  });

  test('deduplicates browser and sticky modifiers', () => {
    const mods = extractModifiers(
      { ctrlKey: true, shiftKey: true, altKey: false, metaKey: false },
      ['ctrl', 'meta'],
    );
    expect(mods.sort()).toEqual(['ctrl', 'meta', 'shift']);
  });

  test('normalizes pixel, line, and page wheel deltas preserving fine trackpad motion', () => {
    expect(normalizeWheelDelta(0, 0)).toBe(0);
    expect(normalizeWheelDelta(1.5, 0)).toBe(1.5);
    expect(normalizeWheelDelta(-3.25, 0)).toBe(-3.25);
    expect(normalizeWheelDelta(3, 1)).toBe(99);
    expect(normalizeWheelDelta(-1, 2)).toBe(-400);
    expect(normalizeWheelDelta(5000, 0)).toBe(1200);
  });
});
