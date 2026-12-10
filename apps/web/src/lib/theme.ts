import { useEffect, useState } from 'react';

export type ThemePreference = 'system' | 'dark' | 'light';
export type ResolvedTheme = 'dark' | 'light';

export const THEME_STORAGE_KEY = 'tailassist.theme';

const listeners = new Set<() => void>();
let currentPreference: ThemePreference = 'system';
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
  root.classList.toggle('dark', resolved === 'dark');
  root.style.colorScheme = resolved;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) {
    meta.setAttribute('content', resolved === 'dark' ? '#0A0B0D' : '#F6F7F9');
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

export function initTheme(): ResolvedTheme {
  currentPreference = readStoredPreference();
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
  };
}
