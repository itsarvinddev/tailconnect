export type ShellKind = 'mac' | 'linux' | 'windows';

export const SHELL_PARAM = 'shell';

const STORAGE_KEY = 'tailconnect.shell';
const KINDS: readonly ShellKind[] = ['mac', 'linux', 'windows'];

function asKind(value: string | null | undefined): ShellKind | null {
  const v = (value ?? '').trim().toLowerCase();
  return (KINDS as readonly string[]).includes(v) ? (v as ShellKind) : null;
}

export interface ShellProbe {
  search: string;
  loopback: boolean;
  userAgent: string;
  standalone: boolean;
  stored: string | null;
}

export function detectShell(probe: ShellProbe): ShellKind | null {
  if (!probe.loopback) return null;
  const explicit = asKind(new URLSearchParams(probe.search).get(SHELL_PARAM));
  if (explicit) return explicit;
  const remembered = asKind(probe.stored);
  if (remembered) return remembered;
  const ua = probe.userAgent;
  // Embedded WKWebView UAs include Macintosh and AppleWebKit/ but omit Safari/.
  if (/Macintosh/.test(ua) && /AppleWebKit\//.test(ua) && !/Safari\//.test(ua)) return 'mac';
  if (probe.standalone) {
    if (/Windows/.test(ua)) return 'windows';
    if (/Macintosh/.test(ua)) return 'mac';
    return 'linux';
  }
  return null;
}

export function stripShellParam(href: string): string {
  const url = new URL(href);
  url.searchParams.delete(SHELL_PARAM);
  return `${url.pathname}${url.search}${url.hash}`;
}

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
  } catch {}
  doc.documentElement.dataset.shell = kind;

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
  win.addEventListener('dragover', (e) => {
    if (e.defaultPrevented || !hasFiles(e)) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'none';
  });
  win.addEventListener('drop', (e) => {
    if (!e.defaultPrevented && hasFiles(e)) e.preventDefault();
  });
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
