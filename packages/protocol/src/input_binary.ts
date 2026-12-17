import type { InputEvent, MouseButton } from './input';

export const BIN_MOUSE_MOVE = 0x01;
export const BIN_MOUSE_DOWN = 0x02;
export const BIN_MOUSE_UP = 0x03;
export const BIN_WHEEL = 0x04;
export const BIN_KEY_DOWN = 0x05;
export const BIN_KEY_UP = 0x06;

export const BIN_MOD_SHIFT = 1 << 0;
export const BIN_MOD_CTRL = 1 << 1;
export const BIN_MOD_ALT = 1 << 2;
export const BIN_MOD_META = 1 << 3;

export const BIN_BUTTON_LEFT = 1;
export const BIN_BUTTON_MIDDLE = 4;
export const BIN_BUTTON_RIGHT = 2;
export const BIN_BUTTON_BACK = 8;
export const BIN_BUTTON_FORWARD = 16;

export const BIN_KEY_FLAG_REPEAT = 1 << 0;

const COORDINATE_SCALE = 65535;

const BUTTON_CODES: Record<MouseButton, number> = {
  left: BIN_BUTTON_LEFT,
  middle: BIN_BUTTON_MIDDLE,
  right: BIN_BUTTON_RIGHT,
  back: BIN_BUTTON_BACK,
  forward: BIN_BUTTON_FORWARD,
};

const MODIFIER_ALIASES: Record<string, number> = {
  shift: BIN_MOD_SHIFT,
  ctrl: BIN_MOD_CTRL,
  control: BIN_MOD_CTRL,
  alt: BIN_MOD_ALT,
  option: BIN_MOD_ALT,
  meta: BIN_MOD_META,
  cmd: BIN_MOD_META,
  command: BIN_MOD_META,
  super: BIN_MOD_META,
};

export function encodeModifiers(modifiers: readonly string[] | undefined): number {
  if (!modifiers || modifiers.length === 0) return 0;
  let bits = 0;
  for (const raw of modifiers) {
    const bit = MODIFIER_ALIASES[raw.toLowerCase()];
    if (bit !== undefined) bits |= bit;
  }
  return bits & 0xff;
}

function quantizeCoord(value: number | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) return 0;
  if (value >= 1) return COORDINATE_SCALE;
  return Math.round(value * COORDINATE_SCALE);
}

function clampDelta(value: number | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value)) return 0;
  if (value > 1e6) return 1e6;
  if (value < -1e6) return -1e6;
  return value;
}

export function canEncodeInputBinary(ev: InputEvent): boolean {
  if (ev.target_id || ev.display_id) return false;
  switch (ev.kind) {
    case 'mouse_move':
      return true;
    case 'mouse_button':
      return ev.button !== undefined && ev.button in BUTTON_CODES;
    case 'mouse_wheel':
      return true;
    case 'key_down':
    case 'key_up':
      return (
        typeof ev.hid_code === 'number' &&
        Number.isInteger(ev.hid_code) &&
        ev.hid_code > 0 &&
        ev.hid_code <= 0xffff
      );
    default:
      return false;
  }
}

export function encodeInputBinary(ev: InputEvent): ArrayBuffer | null {
  if (!canEncodeInputBinary(ev)) return null;
  const mods = encodeModifiers(ev.modifiers);

  switch (ev.kind) {
    case 'mouse_move': {
      const buf = new ArrayBuffer(6);
      const view = new DataView(buf);
      view.setUint8(0, BIN_MOUSE_MOVE);
      view.setUint8(1, mods);
      view.setUint16(2, quantizeCoord(ev.x), true);
      view.setUint16(4, quantizeCoord(ev.y), true);
      return buf;
    }
    case 'mouse_button': {
      const code = ev.button !== undefined ? BUTTON_CODES[ev.button] : undefined;
      if (code === undefined) return null;
      const buf = new ArrayBuffer(7);
      const view = new DataView(buf);
      view.setUint8(0, ev.pressed ? BIN_MOUSE_DOWN : BIN_MOUSE_UP);
      view.setUint8(1, mods);
      view.setUint8(2, code);
      view.setUint16(3, quantizeCoord(ev.x), true);
      view.setUint16(5, quantizeCoord(ev.y), true);
      return buf;
    }
    case 'mouse_wheel': {
      const buf = new ArrayBuffer(10);
      const view = new DataView(buf);
      view.setUint8(0, BIN_WHEEL);
      view.setUint8(1, mods);
      view.setFloat32(2, clampDelta(ev.delta_x), true);
      view.setFloat32(6, clampDelta(ev.delta_y), true);
      return buf;
    }
    case 'key_down':
    case 'key_up': {
      const hid = ev.hid_code;
      if (typeof hid !== 'number' || !Number.isInteger(hid) || hid <= 0 || hid > 0xffff) {
        return null;
      }
      const buf = new ArrayBuffer(5);
      const view = new DataView(buf);
      view.setUint8(0, ev.kind === 'key_down' ? BIN_KEY_DOWN : BIN_KEY_UP);
      view.setUint8(1, mods);
      view.setUint8(2, 0);
      view.setUint16(3, hid, true);
      return buf;
    }
    default:
      return null;
  }
}

// RFC 8259 valid JSON never starts with 0x01..0x06, so binary input frames share the DataChannel with legacy JSON payloads without negotiation.
export function isBinaryInputFrame(payload: Uint8Array | ArrayBuffer | null | undefined): boolean {
  if (!payload || payload.byteLength === 0) return false;
  const first = payload instanceof ArrayBuffer ? new Uint8Array(payload, 0, 1)[0] : payload[0];
  return (
    first === BIN_MOUSE_MOVE ||
    first === BIN_MOUSE_DOWN ||
    first === BIN_MOUSE_UP ||
    first === BIN_WHEEL ||
    first === BIN_KEY_DOWN ||
    first === BIN_KEY_UP
  );
}
