import { isEditableTarget } from './audio/ptt';

export type SessionShortcutAction =
  | 'toggle_mic'
  | 'toggle_cam'
  | 'toggle_laser'
  | 'toggle_pen'
  | 'toggle_record'
  | 'screenshot'
  | 'stage_screen'
  | 'stage_grid'
  | 'stage_spotlight'
  | 'toggle_hud'
  | 'toggle_fullscreen'
  | 'toggle_help'
  | 'escape';

export interface ShortcutKeyLike {
  key: string;
  repeat?: boolean;
  ctrlKey?: boolean;
  altKey?: boolean;
  metaKey?: boolean;
  shiftKey?: boolean;
  target?: EventTarget | null;
}

export interface ShortcutContext {
  /** True when viewer remote HID control is capturing the keyboard. */
  remoteControlActive: boolean;
  /** True when a modal dialog (e.g. shortcuts or QR) is open. */
  modalOpen: boolean;
  /** True for host sessions (viewer-only HUD shortcut skipped). */
  isHost: boolean;
}

/**
 * Resolves single-key session studio shortcuts safely. Never fires when typing
 * in form fields, when modifier keys (Ctrl/Alt/Meta) are held, or while remote
 * HID keyboard control is active.
 */
export function resolveSessionShortcut(
  ev: ShortcutKeyLike,
  ctx: ShortcutContext,
): SessionShortcutAction | null {
  if (ev.repeat || ev.ctrlKey || ev.altKey || ev.metaKey) return null;

  if (ev.key === 'Escape') {
    return ctx.remoteControlActive && !ctx.modalOpen ? null : 'escape';
  }

  if (isEditableTarget(ev.target)) return null;
  if (ctx.remoteControlActive) return null;

  if (ev.key === '?') {
    return 'toggle_help';
  }
  if (ctx.modalOpen) return null;

  switch (ev.key.toLowerCase()) {
    case 'm':
      return 'toggle_mic';
    case 'v':
      return 'toggle_cam';
    case 'l':
      return 'toggle_laser';
    case 'd':
      return 'toggle_pen';
    case 'r':
      return 'toggle_record';
    case 's':
      return 'screenshot';
    case '1':
      return 'stage_screen';
    case '2':
      return 'stage_grid';
    case '3':
      return 'stage_spotlight';
    case 'h':
      return ctx.isHost ? null : 'toggle_hud';
    case 'f':
      return 'toggle_fullscreen';
    default:
      return null;
  }
}
