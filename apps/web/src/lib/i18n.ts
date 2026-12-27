import { useCallback, useEffect, useState } from 'react';
import { en, type LocaleDict, type TranslationKey } from '../locales/en';

export type { TranslationKey } from '../locales/en';

export type LocaleCode = 'en' | 'es' | 'de' | 'fr' | 'ja' | 'ko' | 'pt' | 'zh-Hans' | 'zh-Hant';

type LazyLocaleCode = Exclude<LocaleCode, 'en'>;

const LOADERS: Record<LazyLocaleCode, () => Promise<LocaleDict>> = {
  es: () => import('../locales/es').then((m) => m.es),
  de: () => import('../locales/de').then((m) => m.de),
  fr: () => import('../locales/fr').then((m) => m.fr),
  ja: () => import('../locales/ja').then((m) => m.ja),
  ko: () => import('../locales/ko').then((m) => m.ko),
  pt: () => import('../locales/pt').then((m) => m.pt),
  'zh-Hans': () => import('../locales/zh-Hans').then((m) => m.zhHans),
  'zh-Hant': () => import('../locales/zh-Hant').then((m) => m.zhHant),
};

const DICTS: Record<LocaleCode, LocaleDict> = {
  en,
  es: {},
  de: {},
  fr: {},
  ja: {},
  ko: {},
  pt: {},
  'zh-Hans': {},
  'zh-Hant': {},
};

const loadedLocales = new Set<LocaleCode>(['en']);
const localeLoads = new Map<LocaleCode, Promise<void>>();

export function loadLocale(code: LocaleCode): Promise<void> {
  if (loadedLocales.has(code)) return Promise.resolve();
  const pending = localeLoads.get(code);
  if (pending) return pending;
  const started = LOADERS[code as LazyLocaleCode]()
    .then((dict) => {
      DICTS[code] = Object.assign(dict, DICTS[code]);
      loadedLocales.add(code);
      localeLoads.delete(code);
      if (current === code) notifyLocaleListeners();
    })
    .catch((err: unknown) => {
      localeLoads.delete(code);
      throw err;
    });
  localeLoads.set(code, started);
  return started;
}

export function localeReady(timeoutMs = 1500): Promise<void> {
  const code = getLocale();
  if (loadedLocales.has(code)) return Promise.resolve();
  return new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, timeoutMs);
    const done = () => {
      clearTimeout(timer);
      resolve();
    };
    loadLocale(code).then(done, done);
  });
}

let hostTranslationsLoading: Promise<void> | null = null;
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

const STORAGE_KEY = 'tailconnect.locale';

let current: LocaleCode = 'en';
let initialized = false;
let requested: LocaleCode = 'en';
let revision = 0;
const listeners = new Set<(locale: LocaleCode) => void>();

function notifyLocaleListeners(): void {
  revision++;
  for (const listener of listeners) listener(current);
}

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
    return null;
  }
}

export function initLocale(): LocaleCode {
  if (initialized) return current;
  initialized = true;
  const stored = readStoredLocale();
  current = stored ?? normalizeLocale(window.navigator?.language);
  requested = current;
  if (current !== 'en') {
    try {
      document.documentElement.lang = current;
    } catch {}
    void loadLocale(current).catch(() => {});
  }
  return current;
}

export function getLocale(): LocaleCode {
  return initialized ? current : initLocale();
}

export function setLocale(next: LocaleCode): void {
  if (!DICTS[next]) return;
  initialized = true;
  requested = next;
  if (loadedLocales.has(next)) {
    applyLocale(next);
    return;
  }
  const apply = () => {
    if (requested === next) applyLocale(next);
  };
  loadLocale(next).then(apply, apply);
}

function applyLocale(next: LocaleCode): void {
  if (current === next) return;
  current = next;
  try {
    window.localStorage.setItem(STORAGE_KEY, next);
  } catch {}
  try {
    document.documentElement.lang = next;
  } catch {}
  notifyLocaleListeners();
}

export function onLocaleChange(listener: (locale: LocaleCode) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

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

export function useI18n(): I18n {
  const [locale, setLocaleState] = useState<LocaleCode>(() => getLocale());
  const [, setRevision] = useState(revision);

  useEffect(() => {
    const sync = () => {
      setLocaleState(current);
      setRevision(revision);
    };
    sync();
    return onLocaleChange(sync);
  }, []);

  const change = useCallback((next: LocaleCode) => setLocale(next), []);

  return { t, locale, setLocale: change, locales: LOCALE_CODES, labels: LOCALE_LABELS };
}

export function useHostI18n(enabled = true): I18n {
  const i18n = useI18n();
  const [, refresh] = useState(0);
  useEffect(() => {
    if (!enabled || i18n.locale === 'en') return;
    let active = true;
    void loadHostTranslations()
      .then(() => {
        if (active) refresh((value) => value + 1);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, [i18n.locale, enabled]);
  return i18n;
}
