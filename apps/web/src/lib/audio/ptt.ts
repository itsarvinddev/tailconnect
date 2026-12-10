const PTT_STORAGE_KEY = 'tailassist.meet.pttEnabled';

export interface PttKeyLike {
  code?: string;
  key?: string;
  repeat?: boolean;
  ctrlKey?: boolean;
  altKey?: boolean;
  metaKey?: boolean;
  target?: EventTarget | null;
}

export interface PttContext {
  pttEnabled: boolean;
  /** True when viewer remote HID control is actively capturing keyboard events. */
  remoteControlActive: boolean;
  /** True when a modal dialog (e.g. shortcuts or QR) is open. */
  modalOpen?: boolean;
}

/** Loads persisted Push-to-Talk preference (defaults to false / open mic toggle). */
export function loadPttEnabled(): boolean {
  try {
    return window.localStorage.getItem(PTT_STORAGE_KEY) === '1';
  } catch {
    return false;
  }
}

/** Persists Push-to-Talk preference to localStorage. */
export function savePttEnabled(enabled: boolean): void {
  try {
    window.localStorage.setItem(PTT_STORAGE_KEY, enabled ? '1' : '0');
  } catch {
    // ignore private-browsing storage limits
  }
}

/**
 * Returns true if the event target is a text input, textarea, select, or
 * contentEditable node where Space/letters must go to normal typing.
 */
export function isEditableTarget(target: EventTarget | null | undefined): boolean {
  if (!target || typeof target !== 'object') return false;
  const el = target as { tagName?: string; isContentEditable?: boolean; readOnly?: boolean };
  if (el.isContentEditable) return true;
  const tag = (el.tagName ?? '').toUpperCase();
  if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (tag === 'INPUT') {
    // Ignore hidden readOnly keyTrap only when remote control isn't active;
    // regular inputs always block shortcuts & PTT.
    return !el.readOnly;
  }
  return false;
}

/**
 * Determines whether a keydown/keyup event should drive Spacebar Push-to-Talk.
 * Never fires during text input, modifier chords, key auto-repeat, or while
 * remote HID control is actively forwarding the keyboard to the host desktop.
 */
export function shouldHandlePttKey(ev: PttKeyLike, phase: 'down' | 'up', ctx: PttContext): boolean {
  if (!ctx.pttEnabled || ctx.remoteControlActive || ctx.modalOpen) return false;
  const isSpace = ev.code === 'Space' || ev.key === ' ';
  if (!isSpace) return false;
  if (phase === 'down') {
    if (ev.repeat || ev.ctrlKey || ev.altKey || ev.metaKey) return false;
    if (isEditableTarget(ev.target)) return false;
  }
  return true;
}
