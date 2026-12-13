/**
 * Desktop shell mode. The same UI is served to a guest's browser tab and to the
 * desktop app's own window. Inside the app window it should behave like an app:
 * no text selection on labels, no browser context menu, no browser shortcuts,
 * and a dropped file must not navigate the window away.
 */

export type ShellKind = 'mac' | 'linux' | 'windows';

/** Query parameter the desktop shells add to the URL they open. */
export const SHELL_PARAM = 'shell';

const STORAGE_KEY = 'tailassist.shell';
const KINDS: readonly ShellKind[] = ['mac', 'linux', 'windows'];

function asKind(value: string | null | undefined): ShellKind | null {
  const v = (value ?? '').trim().toLowerCase();
  return (KINDS as readonly string[]).includes(v) ? (v as ShellKind) : null;
}

export interface ShellProbe {
  /** `location.search`. */
  search: string;
  /** True when the page is served from this machine. */
  loopback: boolean;
  userAgent: string;
  /** True when the window has no browser chrome (`display-mode: standalone`). */
  standalone: boolean;
  /** Kind remembered for this window from an earlier load, if any. */
  stored: string | null;
}

/**
 * Decides whether this window is a desktop shell window. Only a page served
 * from this machine can be one: a guest's browser never gets shell behaviour.
 */
export function detectShell(probe: ShellProbe): ShellKind | null {
  if (!probe.loopback) return null;
  const explicit = asKind(new URLSearchParams(probe.search).get(SHELL_PARAM));
  if (explicit) return explicit;
  const remembered = asKind(probe.stored);
  if (remembered) return remembered;
  const ua = probe.userAgent;
  // The Mac app's WKWebView reports AppleWebKit without the Safari token.
  if (/Macintosh/.test(ua) && /AppleWebKit\//.test(ua) && !/Safari\//.test(ua)) return 'mac';
  if (probe.standalone) {
    if (/Windows/.test(ua)) return 'windows';
    if (/Macintosh/.test(ua)) return 'mac';
    return 'linux';
  }
  return null;
}

/** Returns `href` as path + query + hash with the shell parameter removed. */
export function stripShellParam(href: string): string {
  const url = new URL(href);
  url.searchParams.delete(SHELL_PARAM);
  return `${url.pathname}${url.search}${url.hash}`;
}

/** True for elements where the platform's own text menu and selection belong. */
export function isTextTarget(target: EventTarget | null): boolean {
  const el = target as Element | null;
  if (!el || typeof el.closest !== 'function') return false;
  return (
    el.closest(
      'input, textarea, [contenteditable=""], [contenteditable="true"], [data-selectable]',
    ) !== null
  );
}

export interface KeyLike {
  key: string;
  ctrlKey: boolean;
  metaKey: boolean;
  shiftKey: boolean;
  altKey: boolean;
}

/**
 * True for a browser shortcut that has no meaning inside the app window:
 * reload, print, save page, view source, find, history, downloads, bookmarks,
 * open file, developer tools and caret browsing. Clipboard, undo, select-all
 * and zoom shortcuts are left alone.
 */
export function isBrowserShortcut(e: KeyLike, kind: ShellKind): boolean {
  const key = e.key.length === 1 ? e.key.toLowerCase() : e.key;
  if (key === 'F5' || key === 'F3' || key === 'F7' || key === 'F12') return true;
  const mod = kind === 'mac' ? e.metaKey : e.ctrlKey;
  if (!mod) return false;
  if (e.shiftKey) return key === 'r' || key === 'i' || key === 'j' || key === 'c' || key === 'o';
  if (kind === 'mac' && e.altKey) return key === 'i' || key === 'j' || key === 'u';
  return ['r', 'p', 's', 'u', 'f', 'g', 'h', 'j', 'd', 'o'].includes(key);
}

function hasFiles(e: DragEvent): boolean {
  const types = e.dataTransfer?.types;
  return !!types && Array.from(types).includes('Files');
}

/**
 * Applies shell behaviour to this window when it is a desktop shell window.
 * Returns the detected kind, or null in an ordinary browser.
 */
export function initShell(win: Window = window): ShellKind | null {
  const doc = win.document;
  let stored: string | null = null;
  try {
    stored = win.sessionStorage.getItem(STORAGE_KEY);
  } catch {
    stored = null;
  }
  const loc = win.location;
  const host = loc.hostname.toLowerCase().replace(/^\[|\]$/g, '');
  const loopback =
    (loc.protocol === 'http:' || loc.protocol === 'https:') &&
    (host === 'localhost' || host === '::1' || /^127(\.\d{1,3}){3}$/.test(host));
  const kind = detectShell({
    search: loc.search,
    loopback,
    userAgent: win.navigator.userAgent,
    standalone:
      typeof win.matchMedia === 'function' && win.matchMedia('(display-mode: standalone)').matches,
    stored,
  });
  if (new URLSearchParams(loc.search).has(SHELL_PARAM)) {
    win.history.replaceState(win.history.state, '', stripShellParam(loc.href));
  }
  if (!kind) return null;
  try {
    win.sessionStorage.setItem(STORAGE_KEY, kind);
  } catch {
    // Private mode: detection simply runs again on the next load.
  }
  doc.documentElement.dataset.shell = kind;

  // The platform text menu stays on fields and copyable text only.
  doc.addEventListener('contextmenu', (e) => {
    if (!isTextTarget(e.target)) e.preventDefault();
  });
  win.addEventListener(
    'keydown',
    (e) => {
      if (isBrowserShortcut(e, kind)) e.preventDefault();
    },
    { capture: true },
  );
  // A file dropped outside a drop zone would otherwise replace the app with
  // that file. Drop zones call preventDefault themselves and are unaffected.
  win.addEventListener('dragover', (e) => {
    if (e.defaultPrevented || !hasFiles(e)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'none';
  });
  win.addEventListener('drop', (e) => {
    if (!e.defaultPrevented && hasFiles(e)) e.preventDefault();
  });
  // Images and links must not lift off as drag ghosts.
  doc.addEventListener('dragstart', (e) => {
    const el = e.target as Element | null;
    if (
      el &&
      typeof el.closest === 'function' &&
      el.closest('img, a, svg') &&
      !el.closest('[draggable="true"]')
    ) {
      e.preventDefault();
    }
  });
  return kind;
}
