import { useCallback, useEffect, useState } from 'react';
import { de } from '../locales/de';
import { en, type LocaleDict, type TranslationKey } from '../locales/en';
import { es } from '../locales/es';
import { fr } from '../locales/fr';
import { ja } from '../locales/ja';
import { ko } from '../locales/ko';
import { pt } from '../locales/pt';
import { zhHans } from '../locales/zh-Hans';
import { zhHant } from '../locales/zh-Hant';

export type { TranslationKey } from '../locales/en';

export type LocaleCode = 'en' | 'es' | 'de' | 'fr' | 'ja' | 'ko' | 'pt' | 'zh-Hans' | 'zh-Hant';

const DICTS: Record<LocaleCode, LocaleDict> = {
  en,
  es,
  de,
  fr,
  ja,
  ko,
  pt,
  'zh-Hans': zhHans,
  'zh-Hant': zhHant,
};

let hostTranslationsLoading: Promise<void> | null = null;
/** Keep optional host-only strings off the guest landing path. */
export function loadHostTranslations(): Promise<void> {
  hostTranslationsLoading ??= Promise.all([
    import('../locales/hostFeatures'),
    import('../locales/homeTranslations'),
    import('../locales/settingsTranslations'),
  ])
    .then(([{ hostTranslations }, { homeTranslations }, { settingsTranslations }]) => {
      for (const code of Object.keys(hostTranslations) as Array<keyof typeof hostTranslations>) {
        Object.assign(DICTS[code], hostTranslations[code]);
      }
      for (const code of Object.keys(homeTranslations) as Array<keyof typeof homeTranslations>) {
        Object.assign(DICTS[code], homeTranslations[code]);
      }
      for (const code of Object.keys(settingsTranslations) as Array<
        keyof typeof settingsTranslations
      >) {
        Object.assign(DICTS[code], settingsTranslations[code]);
      }
    })
    .catch((err: unknown) => {
      hostTranslationsLoading = null;
      throw err;
    });
  return hostTranslationsLoading;
}

/** Native language names, shown in the language switcher. */
export const LOCALE_LABELS: Record<LocaleCode, string> = {
  en: 'English',
  es: 'Español',
  de: 'Deutsch',
  fr: 'Français',
  ja: '日本語',
  ko: '한국어',
  pt: 'Português',
  'zh-Hans': '简体中文',
  'zh-Hant': '繁體中文',
};

export const LOCALE_CODES = Object.keys(DICTS) as LocaleCode[];

const STORAGE_KEY = 'tailassist.locale';

let current: LocaleCode = 'en';
let initialized = false;
const listeners = new Set<(locale: LocaleCode) => void>();

/**
 * Maps any BCP-47 tag onto a supported locale. Traditional-Chinese regions map
 * to `zh-Hant`, every other `zh-*` tag to `zh-Hans`, and unknown languages fall
 * back to English.
 */
export function normalizeLocale(raw: string | null | undefined): LocaleCode {
  if (!raw) return 'en';
  const tag = raw.trim();
  if (!tag) return 'en';

  if (/^zh/i.test(tag)) {
    return /(^|[-_])(hant|tw|hk|mo)([-_]|$)/i.test(tag) ? 'zh-Hant' : 'zh-Hans';
  }

  const base = tag.split(/[-_]/)[0]?.toLowerCase() ?? '';
  const match = LOCALE_CODES.find((code) => code === base);
  return match ?? 'en';
}

function readStoredLocale(): LocaleCode | null {
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return null;
    const normalized = normalizeLocale(raw);
    return normalized;
  } catch {
    // Storage can be unavailable (private mode, sandboxed iframe).
    return null;
  }
}

/** Resolves the startup locale once: stored preference, else browser language. */
export function initLocale(): LocaleCode {
  if (initialized) return current;
  initialized = true;
  const stored = readStoredLocale();
  current = stored ?? normalizeLocale(window.navigator?.language);
  if (current !== 'en') {
    try {
      document.documentElement.lang = current;
    } catch {
      // ignore
    }
  }
  return current;
}

export function getLocale(): LocaleCode {
  return initialized ? current : initLocale();
}

export function setLocale(next: LocaleCode): void {
  if (!DICTS[next]) return;
  initialized = true;
  if (current === next) return;
  current = next;
  try {
    window.localStorage.setItem(STORAGE_KEY, next);
  } catch {
    // ignore storage failures — the in-memory locale still applies.
  }
  try {
    document.documentElement.lang = next;
  } catch {
    // ignore
  }
  for (const listener of listeners) listener(next);
}

export function onLocaleChange(listener: (locale: LocaleCode) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/**
 * Translates `key`, substituting `{placeholder}` tokens from `vars`.
 * Falls back to English, then to the key itself, so a missing translation can
 * never render an empty label.
 */
export function t(key: TranslationKey | string, vars?: Record<string, string | number>): string {
  const dict = DICTS[current] ?? en;
  const template =
    (dict as Record<string, string>)[key] ?? (en as Record<string, string>)[key] ?? key;
  if (!vars) return template;
  return template.replace(/\{(\w+)\}/g, (match, name: string) => {
    const value = vars[name];
    return value === undefined ? match : String(value);
  });
}

export interface I18n {
  t: typeof t;
  locale: LocaleCode;
  setLocale: (next: LocaleCode) => void;
  locales: LocaleCode[];
  labels: Record<LocaleCode, string>;
}

/** React binding: re-renders the calling component when the locale changes. */
export function useI18n(): I18n {
  const [locale, setLocaleState] = useState<LocaleCode>(() => getLocale());

  useEffect(() => {
    return onLocaleChange((next) => setLocaleState(next));
  }, []);

  const change = useCallback((next: LocaleCode) => setLocale(next), []);

  return { t, locale, setLocale: change, locales: LOCALE_CODES, labels: LOCALE_LABELS };
}

/** Host controls progressively load their locale while English remains available. */
export function useHostI18n(): I18n {
  const i18n = useI18n();
  const [, refresh] = useState(0);
  useEffect(() => {
    if (i18n.locale === 'en') return;
    let active = true;
    void loadHostTranslations()
      .then(() => {
        if (active) refresh((value) => value + 1);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [i18n.locale]);
  return i18n;
}
