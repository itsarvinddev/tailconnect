import { useEffect, useState } from 'react';

export type ThemePreference = 'system' | 'dark' | 'light';
export type ResolvedTheme = 'dark' | 'light';

export const THEME_STORAGE_KEY = 'tailassist.theme';

/** Colour themes. Each one has its own dark and light mode in index.css. */
export const PALETTES = ['pointer-t', 'sea-glass', 'dusk', 'paper-crane', 'ribbon'] as const;
export type Palette = (typeof PALETTES)[number];
export const DEFAULT_PALETTE: Palette = 'pointer-t';
export const PALETTE_STORAGE_KEY = 'tailassist.palette';

export function parsePalette(raw: unknown): Palette {
  return (PALETTES as readonly unknown[]).includes(raw) ? (raw as Palette) : DEFAULT_PALETTE;
}

const listeners = new Set<() => void>();
let currentPreference: ThemePreference = 'system';
let currentPalette: Palette = DEFAULT_PALETTE;
let mediaListenerBound = false;

function readStoredPreference(): ThemePreference {
  try {
    const raw = window.localStorage.getItem(THEME_STORAGE_KEY);
    if (raw === 'dark' || raw === 'light' || raw === 'system') return raw;
  } catch {
    // Storage can be blocked in private/sandboxed contexts.
  }
  return 'system';
}

function writeStoredPreference(pref: ThemePreference): void {
  try {
    window.localStorage.setItem(THEME_STORAGE_KEY, pref);
  } catch {
    // Ignore storage write errors.
  }
}

function readStoredPalette(): Palette {
  try {
    return parsePalette(window.localStorage.getItem(PALETTE_STORAGE_KEY));
  } catch {
    return DEFAULT_PALETTE;
  }
}

function writeStoredPalette(palette: Palette): void {
  try {
    window.localStorage.setItem(PALETTE_STORAGE_KEY, palette);
  } catch {
    // Ignore storage write errors.
  }
}

export function resolveTheme(pref: ThemePreference, systemPrefersDark: boolean): ResolvedTheme {
  if (pref === 'dark' || pref === 'light') return pref;
  return systemPrefersDark ? 'dark' : 'light';
}

function systemIsDark(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true;
  return window.matchMedia('(prefers-color-scheme: dark)').matches;
}

function applyResolvedTheme(resolved: ResolvedTheme): void {
  if (typeof document === 'undefined') return;
  const root = document.documentElement;
  root.setAttribute('data-theme', resolved);
  root.setAttribute('data-palette', currentPalette);
  root.classList.toggle('dark', resolved === 'dark');
  root.style.colorScheme = resolved;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) {
    // The window chrome takes the sidebar colour of the active theme.
    const rail =
      typeof getComputedStyle === 'function'
        ? getComputedStyle(root).getPropertyValue('--theme-color').trim()
        : '';
    // Keep the initial colour from index.html until the stylesheet is available.
    if (rail) meta.setAttribute('content', rail);
  }
}

function notify(): void {
  for (const listener of listeners) listener();
}

export function getThemePreference(): ThemePreference {
  return currentPreference;
}

export function getResolvedTheme(): ResolvedTheme {
  return resolveTheme(currentPreference, systemIsDark());
}

export function setThemePreference(next: ThemePreference): void {
  currentPreference = next;
  writeStoredPreference(next);
  applyResolvedTheme(getResolvedTheme());
  notify();
}

export function getPalette(): Palette {
  return currentPalette;
}

export function setPalette(next: Palette): void {
  currentPalette = parsePalette(next);
  writeStoredPalette(currentPalette);
  applyResolvedTheme(getResolvedTheme());
  notify();
}

export function initTheme(): ResolvedTheme {
  currentPreference = readStoredPreference();
  currentPalette = readStoredPalette();
  const resolved = getResolvedTheme();
  applyResolvedTheme(resolved);

  if (
    !mediaListenerBound &&
    typeof window !== 'undefined' &&
    typeof window.matchMedia === 'function'
  ) {
    mediaListenerBound = true;
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const onChange = () => {
      if (currentPreference === 'system') {
        applyResolvedTheme(getResolvedTheme());
        notify();
      }
    };
    mq.addEventListener?.('change', onChange);
  }

  return resolved;
}

export function useTheme() {
  const [, setTick] = useState(0);

  useEffect(() => {
    const onUpdate = () => setTick((n) => n + 1);
    listeners.add(onUpdate);
    return () => {
      listeners.delete(onUpdate);
    };
  }, []);

  return {
    preference: currentPreference,
    resolved: getResolvedTheme(),
    setPreference: setThemePreference,
    palette: currentPalette,
    setPalette,
  };
}
