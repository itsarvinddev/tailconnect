import { useEffect, useState } from 'react';
import mark from '../components/pointer-t.json';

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
  if (typeof getComputedStyle !== 'function') return;
  const style = getComputedStyle(root);
  const rail = style.getPropertyValue('--theme-color').trim();
  if (!rail) return; // Keep the first-paint defaults until the stylesheet loads.
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', rail);

  // A tab icon cannot inherit page colours. Use the compact cut for the small gap at 16px.
  const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
  const letter = style.getPropertyValue('--logo-letter').trim();
  const pointer = style.getPropertyValue('--logo-pointer').trim();
  if (icon && letter && pointer) {
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">
      <path fill="${rail}" d="${mark.tile}"/>
      <g transform="translate(7 7) scale(0.86) rotate(${mark.angle} 46 45)">
        <path fill="${letter}" d="${mark.compactLetter}"/>
        <path fill="${pointer}" d="${mark.pointer}"/>
      </g>
    </svg>`;
    icon.href = `data:image/svg+xml,${encodeURIComponent(svg)}`;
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
