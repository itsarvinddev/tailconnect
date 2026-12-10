import type { MouseButton } from '@tailassist/protocol';

// Standard USB HID Usage Page 0x07 (Keyboard/Keypad) scancode table.
const KEY_CODE_TO_HID: Record<string, number> = {
  KeyA: 4,
  KeyB: 5,
  KeyC: 6,
  KeyD: 7,
  KeyE: 8,
  KeyF: 9,
  KeyG: 10,
  KeyH: 11,
  KeyI: 12,
  KeyJ: 13,
  KeyK: 14,
  KeyL: 15,
  KeyM: 16,
  KeyN: 17,
  KeyO: 18,
  KeyP: 19,
  KeyQ: 20,
  KeyR: 21,
  KeyS: 22,
  KeyT: 23,
  KeyU: 24,
  KeyV: 25,
  KeyW: 26,
  KeyX: 27,
  KeyY: 28,
  KeyZ: 29,
  Digit1: 30,
  Digit2: 31,
  Digit3: 32,
  Digit4: 33,
  Digit5: 34,
  Digit6: 35,
  Digit7: 36,
  Digit8: 37,
  Digit9: 38,
  Digit0: 39,
  Enter: 40,
  Escape: 41,
  Backspace: 42,
  Tab: 43,
  Space: 44,
  Minus: 45,
  Equal: 46,
  BracketLeft: 47,
  BracketRight: 48,
  Backslash: 49,
  Semicolon: 51,
  Quote: 52,
  Backquote: 53,
  Comma: 54,
  Period: 55,
  Slash: 56,
  CapsLock: 57,
  F1: 58,
  F2: 59,
  F3: 60,
  F4: 61,
  F5: 62,
  F6: 63,
  F7: 64,
  F8: 65,
  F9: 66,
  F10: 67,
  F11: 68,
  F12: 69,
  PrintScreen: 70,
  ScrollLock: 71,
  Pause: 72,
  Insert: 73,
  Home: 74,
  PageUp: 75,
  Delete: 76,
  End: 77,
  PageDown: 78,
  ArrowRight: 79,
  ArrowLeft: 80,
  ArrowDown: 81,
  ArrowUp: 82,
  NumLock: 83,
  NumpadDivide: 84,
  NumpadMultiply: 85,
  NumpadSubtract: 86,
  NumpadAdd: 87,
  NumpadEnter: 88,
  Numpad1: 89,
  Numpad2: 90,
  Numpad3: 91,
  Numpad4: 92,
  Numpad5: 93,
  Numpad6: 94,
  Numpad7: 95,
  Numpad8: 96,
  Numpad9: 97,
  Numpad0: 98,
  NumpadDecimal: 99,
  IntlBackslash: 100,
  ContextMenu: 101,
  ControlLeft: 224,
  ShiftLeft: 225,
  AltLeft: 226,
  MetaLeft: 227,
  ControlRight: 228,
  ShiftRight: 229,
  AltRight: 230,
  MetaRight: 231,
};

const KEY_FALLBACK_TO_HID: Record<string, number> = {
  Enter: 40,
  Escape: 41,
  Backspace: 42,
  Tab: 43,
  ' ': 44,
  '-': 45,
  '=': 46,
  '[': 47,
  ']': 48,
  '\\': 49,
  ';': 51,
  "'": 52,
  '`': 53,
  ',': 54,
  '.': 55,
  '/': 56,
  CapsLock: 57,
  Insert: 73,
  Home: 74,
  PageUp: 75,
  Delete: 76,
  End: 77,
  PageDown: 78,
  ArrowRight: 79,
  ArrowLeft: 80,
  ArrowDown: 81,
  ArrowUp: 82,
  Control: 224,
  Shift: 225,
  Alt: 226,
  Meta: 227,
};

export function browserKeyToHID(code: string, key?: string): number {
  const direct = KEY_CODE_TO_HID[code];
  if (direct) return direct;
  if (!key) return 0;
  if (KEY_FALLBACK_TO_HID[key]) return KEY_FALLBACK_TO_HID[key];
  if (key.length === 1) {
    const ch = key.toUpperCase();
    if (ch >= 'A' && ch <= 'Z') {
      return 4 + (ch.charCodeAt(0) - 65);
    }
    if (ch >= '1' && ch <= '9') {
      return 30 + (ch.charCodeAt(0) - 49);
    }
    if (ch === '0') return 39;
  }
  return 0;
}

export function isModifierHID(hid: number): boolean {
  return hid >= 224 && hid <= 231;
}

export function isMacOSName(osName?: string | null): boolean {
  const low = (osName ?? '').trim().toLowerCase();
  return low.includes('darwin') || low.includes('macos') || low.includes('mac os') || low === 'mac';
}

export function isLocalMacOS(): boolean {
  if (typeof navigator === 'undefined') return false;
  const plat =
    (navigator as Navigator & { userAgentData?: { platform?: string } }).userAgentData?.platform ??
    navigator.platform ??
    navigator.userAgent ??
    '';
  return /mac|darwin/i.test(plat);
}

/**
 * Swaps Control <-> Meta (Cmd) HID codes and modifier flags when controlling
 * across macOS <-> Linux/Windows so Copy/Paste/Undo/Select-All/Tab shortcuts
 * feel native on both sides.
 */
export function remapCrossOSKey(
  hid: number,
  modifiers: string[],
  swapCtrlCmd: boolean,
): { hid: number; modifiers: string[] } {
  if (!swapCtrlCmd) {
    return { hid, modifiers };
  }
  let mappedHid = hid;
  if (hid === 224) mappedHid = 227;
  else if (hid === 228) mappedHid = 231;
  else if (hid === 227) mappedHid = 224;
  else if (hid === 231) mappedHid = 228;

  const mappedMods = modifiers.map((m) => {
    const low = m.toLowerCase();
    if (low === 'ctrl' || low === 'control') return 'meta';
    if (low === 'meta' || low === 'cmd' || low === 'command' || low === 'super') return 'ctrl';
    return m;
  });
  return { hid: mappedHid, modifiers: mappedMods };
}

export function browserButtonToProtocol(button: number): MouseButton {
  switch (button) {
    case 0:
      return 'left';
    case 1:
      return 'middle';
    case 2:
      return 'right';
    case 3:
      return 'back';
    case 4:
      return 'forward';
    default:
      return 'left';
  }
}

export function extractModifiers(
  ev: { ctrlKey: boolean; shiftKey: boolean; altKey: boolean; metaKey: boolean },
  sticky: string[] = [],
): string[] {
  const mods = new Set<string>(sticky);
  if (ev.ctrlKey) mods.add('ctrl');
  if (ev.shiftKey) mods.add('shift');
  if (ev.altKey) mods.add('alt');
  if (ev.metaKey) mods.add('meta');
  return Array.from(mods);
}

/**
 * Maps browser client pointer coordinates to normalized [0.0, 1.0] space
 * inside an object-contain video surface so letterboxing never skews cursor aim.
 */
export function normalizePointerInViewport(
  clientX: number,
  clientY: number,
  rect: DOMRect,
  videoWidth = 0,
  videoHeight = 0,
): { x: number; y: number } {
  let contentLeft = rect.left;
  let contentTop = rect.top;
  let contentWidth = rect.width;
  let contentHeight = rect.height;

  if (videoWidth > 0 && videoHeight > 0 && rect.width > 0 && rect.height > 0) {
    const videoAspect = videoWidth / videoHeight;
    const boxAspect = rect.width / rect.height;
    if (videoAspect > boxAspect) {
      contentHeight = rect.width / videoAspect;
      contentTop = rect.top + (rect.height - contentHeight) / 2;
    } else {
      contentWidth = rect.height * videoAspect;
      contentLeft = rect.left + (rect.width - contentWidth) / 2;
    }
  }

  const rawX = contentWidth > 0 ? (clientX - contentLeft) / contentWidth : 0;
  const rawY = contentHeight > 0 ? (clientY - contentTop) / contentHeight : 0;
  return {
    x: Math.max(0, Math.min(1, Number(rawX.toFixed(4)))),
    y: Math.max(0, Math.min(1, Number(rawY.toFixed(4)))),
  };
}

/**
 * Normalizes a DOM WheelEvent delta across pixel (trackpad/Chrome/Safari),
 * line (Firefox mouse wheel), and page modes into consistent CSS pixels while
 * preserving fine trackpad precision so Linux/Windows smooth scrolling stays 1:1.
 */
export function normalizeWheelDelta(delta: number, deltaMode: number): number {
  if (!Number.isFinite(delta) || delta === 0) return 0;
  let px = delta;
  if (deltaMode === 1) {
    px = delta * 33; // DOM_DELTA_LINE (~3 lines = ~100px = 1 mouse notch)
  } else if (deltaMode === 2) {
    px = delta * 400; // DOM_DELTA_PAGE
  }
  const clamped = Math.max(-1200, Math.min(1200, px));
  return Math.round(clamped * 100) / 100;
}
