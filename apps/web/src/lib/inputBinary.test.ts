import { describe, expect, test } from 'bun:test';
import type { InputEvent } from '@tailassist/protocol';
import {
  BIN_BUTTON_BACK,
  BIN_BUTTON_FORWARD,
  BIN_BUTTON_LEFT,
  BIN_BUTTON_MIDDLE,
  BIN_BUTTON_RIGHT,
  BIN_KEY_DOWN,
  BIN_KEY_UP,
  BIN_MOD_ALT,
  BIN_MOD_CTRL,
  BIN_MOD_META,
  BIN_MOD_SHIFT,
  BIN_MOUSE_DOWN,
  BIN_MOUSE_MOVE,
  BIN_MOUSE_UP,
  BIN_WHEEL,
  canEncodeInputBinary,
  encodeInputBinary,
  encodeModifiers,
  isBinaryInputFrame,
} from '@tailassist/protocol';

function bytes(buf: ArrayBuffer): Uint8Array {
  return new Uint8Array(buf);
}

function view(buf: ArrayBuffer): DataView {
  return new DataView(buf);
}

describe('encodeInputBinary', () => {
  test('encodes a 6-byte mouse move with quantized coordinates', () => {
    const raw = encodeInputBinary({ kind: 'mouse_move', x: 0, y: 1 });
    expect(raw).not.toBeNull();
    const buf = raw as ArrayBuffer;
    expect(buf.byteLength).toBe(6);
    const dv = view(buf);
    expect(dv.getUint8(0)).toBe(BIN_MOUSE_MOVE);
    expect(dv.getUint8(1)).toBe(0);
    expect(dv.getUint16(2, true)).toBe(0);
    expect(dv.getUint16(4, true)).toBe(65535);
  });

  test('quantizes coordinates to the nearest u16 step', () => {
    const raw = encodeInputBinary({ kind: 'mouse_move', x: 0.25, y: 0.5 }) as ArrayBuffer;
    const dv = view(raw);
    expect(dv.getUint16(2, true)).toBe(Math.round(0.25 * 65535));
    expect(dv.getUint16(4, true)).toBe(Math.round(0.5 * 65535));
  });

  test('clamps out-of-range coordinates instead of wrapping', () => {
    const raw = encodeInputBinary({ kind: 'mouse_move', x: -3, y: 42 }) as ArrayBuffer;
    const dv = view(raw);
    expect(dv.getUint16(2, true)).toBe(0);
    expect(dv.getUint16(4, true)).toBe(65535);
  });

  test('collapses non-finite coordinates to the origin', () => {
    // Must match internal/protocol/input_binary.go exactly: NaN and ±Inf all map
    // to 0 so a frame produced on either side decodes identically.
    for (const value of [Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY]) {
      const raw = encodeInputBinary({ kind: 'mouse_move', x: value, y: value }) as ArrayBuffer;
      const dv = view(raw);
      expect(dv.getUint16(2, true)).toBe(0);
      expect(dv.getUint16(4, true)).toBe(0);
    }
  });

  test('encodes a 7-byte button press and release', () => {
    const down = encodeInputBinary({
      kind: 'mouse_button',
      x: 0.5,
      y: 0.5,
      button: 'left',
      pressed: true,
    }) as ArrayBuffer;
    expect(down.byteLength).toBe(7);
    expect(view(down).getUint8(0)).toBe(BIN_MOUSE_DOWN);
    expect(view(down).getUint8(2)).toBe(BIN_BUTTON_LEFT);

    const up = encodeInputBinary({
      kind: 'mouse_button',
      x: 0.5,
      y: 0.5,
      button: 'right',
      pressed: false,
    }) as ArrayBuffer;
    expect(view(up).getUint8(0)).toBe(BIN_MOUSE_UP);
    expect(view(up).getUint8(2)).toBe(BIN_BUTTON_RIGHT);
  });

  test('maps every supported pointer button', () => {
    const expected: Array<[InputEvent['button'], number]> = [
      ['left', BIN_BUTTON_LEFT],
      ['middle', BIN_BUTTON_MIDDLE],
      ['right', BIN_BUTTON_RIGHT],
      ['back', BIN_BUTTON_BACK],
      ['forward', BIN_BUTTON_FORWARD],
    ];
    for (const [button, code] of expected) {
      const raw = encodeInputBinary({
        kind: 'mouse_button',
        x: 0,
        y: 0,
        button,
        pressed: true,
      }) as ArrayBuffer;
      expect(view(raw).getUint8(2)).toBe(code);
    }
  });

  test('encodes a 10-byte wheel frame with float32 deltas', () => {
    const raw = encodeInputBinary({
      kind: 'mouse_wheel',
      delta_x: -12.5,
      delta_y: 99.25,
    }) as ArrayBuffer;
    expect(raw.byteLength).toBe(10);
    const dv = view(raw);
    expect(dv.getUint8(0)).toBe(BIN_WHEEL);
    expect(dv.getFloat32(2, true)).toBeCloseTo(-12.5, 5);
    expect(dv.getFloat32(6, true)).toBeCloseTo(99.25, 5);
  });

  test('zeroes non-finite wheel deltas', () => {
    const raw = encodeInputBinary({
      kind: 'mouse_wheel',
      delta_x: Number.NaN,
      delta_y: Number.POSITIVE_INFINITY,
    }) as ArrayBuffer;
    const dv = view(raw);
    expect(dv.getFloat32(2, true)).toBe(0);
    expect(dv.getFloat32(6, true)).toBe(0);
  });

  test('encodes a 5-byte key frame', () => {
    const down = encodeInputBinary({
      kind: 'key_down',
      hid_code: 4,
      modifiers: ['meta'],
    }) as ArrayBuffer;
    expect(down.byteLength).toBe(5);
    const dv = view(down);
    expect(dv.getUint8(0)).toBe(BIN_KEY_DOWN);
    expect(dv.getUint8(1)).toBe(BIN_MOD_META);
    expect(dv.getUint16(3, true)).toBe(4);

    const up = encodeInputBinary({ kind: 'key_up', hid_code: 65535 }) as ArrayBuffer;
    expect(view(up).getUint8(0)).toBe(BIN_KEY_UP);
    expect(view(up).getUint16(3, true)).toBe(65535);
  });

  test('returns null for events with no binary representation', () => {
    const rejected: InputEvent[] = [
      { kind: 'type_text', text: 'hello' },
      { kind: 'release_all' },
      { kind: 'mouse_move', x: 0, y: 0, target_id: 'p_peer' },
      { kind: 'mouse_move', x: 0, y: 0, display_id: 'display-0' },
      { kind: 'mouse_button', x: 0, y: 0, pressed: true },
      { kind: 'key_down', hid_code: 0 },
      { kind: 'key_down', hid_code: -1 },
      { kind: 'key_down', hid_code: 4.5 },
      { kind: 'key_up', hid_code: Number.NaN },
      { kind: 'key_up', hid_code: Number.POSITIVE_INFINITY },
      { kind: 'key_down', hid_code: 0x10000 },
    ];
    for (const ev of rejected) {
      expect(canEncodeInputBinary(ev)).toBe(false);
      expect(encodeInputBinary(ev)).toBeNull();
    }
  });
});

describe('encodeModifiers', () => {
  test('folds every accepted alias onto its bit', () => {
    expect(encodeModifiers(undefined)).toBe(0);
    expect(encodeModifiers([])).toBe(0);
    expect(encodeModifiers(['shift'])).toBe(BIN_MOD_SHIFT);
    expect(encodeModifiers(['Shift'])).toBe(BIN_MOD_SHIFT);
    expect(encodeModifiers(['ctrl'])).toBe(BIN_MOD_CTRL);
    expect(encodeModifiers(['control'])).toBe(BIN_MOD_CTRL);
    expect(encodeModifiers(['alt'])).toBe(BIN_MOD_ALT);
    expect(encodeModifiers(['option'])).toBe(BIN_MOD_ALT);
    expect(encodeModifiers(['meta'])).toBe(BIN_MOD_META);
    expect(encodeModifiers(['cmd'])).toBe(BIN_MOD_META);
    expect(encodeModifiers(['command'])).toBe(BIN_MOD_META);
    expect(encodeModifiers(['super'])).toBe(BIN_MOD_META);
    expect(encodeModifiers(['hyper', 'fn'])).toBe(0);
  });

  test('combines multiple modifiers', () => {
    expect(encodeModifiers(['ctrl', 'shift', 'alt', 'meta'])).toBe(
      BIN_MOD_CTRL | BIN_MOD_SHIFT | BIN_MOD_ALT | BIN_MOD_META,
    );
    expect(encodeModifiers(['ctrl', 'control'])).toBe(BIN_MOD_CTRL);
  });
});

describe('isBinaryInputFrame', () => {
  test('recognizes binary discriminators', () => {
    const frames = [
      BIN_MOUSE_MOVE,
      BIN_MOUSE_DOWN,
      BIN_MOUSE_UP,
      BIN_WHEEL,
      BIN_KEY_DOWN,
      BIN_KEY_UP,
    ];
    for (const type of frames) {
      expect(isBinaryInputFrame(new Uint8Array([type, 0, 0, 0, 0, 0]))).toBe(true);
      expect(isBinaryInputFrame(new Uint8Array([type]).buffer)).toBe(true);
    }
  });

  test('never treats JSON as binary', () => {
    for (const text of ['{"kind":"mouse_move"}', '  {}', '[1]', '"x"', '123', 'true', 'null']) {
      expect(isBinaryInputFrame(new TextEncoder().encode(text))).toBe(false);
    }
    expect(isBinaryInputFrame(null)).toBe(false);
    expect(isBinaryInputFrame(undefined)).toBe(false);
    expect(isBinaryInputFrame(new ArrayBuffer(0))).toBe(false);
    expect(isBinaryInputFrame(new Uint8Array(0))).toBe(false);
  });
});

describe('binary frames are smaller than JSON', () => {
  test('every hot-path event shrinks', () => {
    const events: InputEvent[] = [
      { kind: 'mouse_move', x: 0.5123, y: 0.4871 },
      { kind: 'mouse_button', x: 0.5, y: 0.5, button: 'left', pressed: true, modifiers: ['ctrl'] },
      { kind: 'mouse_wheel', delta_x: 1, delta_y: -120 },
      { kind: 'key_down', hid_code: 4, modifiers: ['shift'] },
    ];
    for (const ev of events) {
      const raw = encodeInputBinary(ev) as ArrayBuffer;
      const jsonBytes = new TextEncoder().encode(JSON.stringify(ev));
      expect(raw.byteLength).toBeLessThan(jsonBytes.byteLength);
    }
  });

  test('a 120 Hz pointer burst drops from ~80 B to 6 B per frame', () => {
    const raw = encodeInputBinary({ kind: 'mouse_move', x: 0.5, y: 0.5 }) as ArrayBuffer;
    expect(bytes(raw).byteLength).toBe(6);
  });
});
