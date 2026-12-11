import type { InputEvent, MouseButton } from './input';

/**
 * Compact binary HID input frames replace JSON on the high-frequency mouse,
 * wheel, and keyboard DataChannel hot path.
 *
 * Wire format v1 (all multi-byte fields little-endian). The first byte is the
 * frame discriminator: values 0x01..0x06 are binary input frames, while every
 * other leading byte keeps the legacy JSON path. JSON never starts with a byte
 * in 0x01..0x06 (RFC 8259 only allows `{`, `[`, `"`, a digit, a literal, or
 * whitespace first), so a single DataChannel can carry both encodings without
 * negotiation and older peers keep working unchanged.
 *
 * ```
 * 0x01 MOUSE_MOVE   6 bytes  [0]=0x01 [1]=modifiers [2:4]=x u16 [4:6]=y u16
 * 0x02 MOUSE_DOWN   7 bytes  [0]=0x02 [1]=modifiers [2]=button [3:5]=x u16 [5:7]=y u16
 * 0x03 MOUSE_UP     7 bytes  [0]=0x03 [1]=modifiers [2]=button [3:5]=x u16 [5:7]=y u16
 * 0x04 WHEEL       10 bytes  [0]=0x04 [1]=modifiers [2:6]=delta_x f32 [6:10]=delta_y f32
 * 0x05 KEY_DOWN     5 bytes  [0]=0x05 [1]=modifiers [2]=flags [3:5]=hid_code u16
 * 0x06 KEY_UP       5 bytes  [0]=0x06 [1]=modifiers [2]=flags [3:5]=hid_code u16
 * ```
 *
 * Pointer coordinates are quantized to 16 bits over the normalized [0, 1]
 * range, bounding the worst-case error at 1/65535 (about 0.06 px on a 3840 px
 * wide display). This mirrors `internal/protocol/input_binary.go` byte for byte.
 */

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

/** Folds modifier names into the 4-bit wire bitmask. */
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

/**
 * Returns true when `ev` can be represented as a fixed-size binary frame.
 *
 * Routing metadata (`target_id`, `display_id`) has no room in the fixed-size
 * frames, so peer-targeted input and display-scoped events stay on the JSON
 * path. `type_text` and `release_all` are low frequency and also stay JSON.
 */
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

/**
 * Encodes `ev` into its compact binary frame, or returns `null` when the event
 * has no binary representation and the caller must fall back to JSON.
 */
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

/** Reports whether `payload` begins with a binary input frame discriminator. */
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
