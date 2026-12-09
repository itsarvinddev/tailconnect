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

export function browserKeyToHID(code: string): number {
  return KEY_CODE_TO_HID[code] ?? 0;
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
