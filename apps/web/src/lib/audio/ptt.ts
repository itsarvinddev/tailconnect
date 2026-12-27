const PTT_STORAGE_KEY = 'tailconnect.meet.pttEnabled';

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
  remoteControlActive: boolean;
  modalOpen?: boolean;
}

export function loadPttEnabled(): boolean {
  try {
    return window.localStorage.getItem(PTT_STORAGE_KEY) === '1';
  } catch {
    return false;
  }
}

export function savePttEnabled(enabled: boolean): void {
  try {
    window.localStorage.setItem(PTT_STORAGE_KEY, enabled ? '1' : '0');
  } catch {}
}

export function isEditableTarget(target: EventTarget | null | undefined): boolean {
  if (!target || typeof target !== 'object') return false;
  const el = target as { tagName?: string; isContentEditable?: boolean; readOnly?: boolean };
  if (el.isContentEditable) return true;
  const tag = (el.tagName ?? '').toUpperCase();
  if (tag === 'TEXTAREA' || tag === 'SELECT') return true;
  if (tag === 'INPUT') {
    return !el.readOnly;
  }
  return false;
}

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
