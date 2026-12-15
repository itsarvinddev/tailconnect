import { describe, expect, test } from 'bun:test';
import { de } from '../locales/de';
import { en } from '../locales/en';
import { es } from '../locales/es';
import { fr } from '../locales/fr';
import { ja } from '../locales/ja';
import { ko } from '../locales/ko';
import { pt } from '../locales/pt';
import { zhHans } from '../locales/zh-Hans';
import { zhHant } from '../locales/zh-Hant';
import {
  getLocale,
  LOCALE_CODES,
  loadHostTranslations,
  loadLocale,
  normalizeLocale,
  onLocaleChange,
  setLocale,
  t,
} from './i18n';

// Host strings first, then each language: the order a host page can see when a
// language arrives late. The checks below need every table complete.
await loadHostTranslations();
await Promise.all(LOCALE_CODES.map((code) => loadLocale(code)));

describe('normalizeLocale', () => {
  test('maps base languages onto supported locales', () => {
    expect(normalizeLocale('en')).toBe('en');
    expect(normalizeLocale('es')).toBe('es');
    expect(normalizeLocale('de-AT')).toBe('de');
    expect(normalizeLocale('fr_CA')).toBe('fr');
    expect(normalizeLocale('pt-BR')).toBe('pt');
    expect(normalizeLocale('ja-JP')).toBe('ja');
    expect(normalizeLocale('ko-KR')).toBe('ko');
  });

  test('splits Chinese into Simplified and Traditional', () => {
    expect(normalizeLocale('zh')).toBe('zh-Hans');
    expect(normalizeLocale('zh-CN')).toBe('zh-Hans');
    expect(normalizeLocale('zh-SG')).toBe('zh-Hans');
    expect(normalizeLocale('zh-TW')).toBe('zh-Hant');
    expect(normalizeLocale('zh-HK')).toBe('zh-Hant');
    expect(normalizeLocale('zh-Hant')).toBe('zh-Hant');
  });

  test('falls back to English for anything unsupported', () => {
    expect(normalizeLocale('xx')).toBe('en');
    expect(normalizeLocale('')).toBe('en');
    expect(normalizeLocale(null)).toBe('en');
    expect(normalizeLocale(undefined)).toBe('en');
    expect(normalizeLocale('   ')).toBe('en');
  });
});

describe('t', () => {
  test('resolves English strings by default', () => {
    expect(t('common.copy')).toBe('Copy');
    expect(t('session.viewOnly')).toBe('View Only');
  });

  test('falls back to the key when it is unknown', () => {
    expect(t('does.not.exist')).toBe('does.not.exist');
  });

  test('substitutes {placeholders} and leaves unknown ones intact', () => {
    expect(t('missing.{name}', { name: 'Arvind' })).toBe('missing.Arvind');
    expect(t('missing.{name}')).toBe('missing.{name}');
  });
});

describe('locale tables', () => {
  const tables = { es, de, fr, ja, ko, pt, zhHans, zhHant };
  const englishKeys = Object.keys(en).sort();

  test('every locale uses the current app name', () => {
    for (const [name, dict] of Object.entries({ en, ...tables })) {
      expect(dict['home.brand'], name).toBe('TailConnect');
    }
  });

  test('every locale covers exactly the English key set', () => {
    for (const [name, dict] of Object.entries(tables)) {
      expect(Object.keys(dict).sort(), `${name} key set`).toEqual(englishKeys);
    }
  });

  test('no locale ships an empty or whitespace-only string', () => {
    for (const [name, dict] of Object.entries(tables)) {
      for (const [key, value] of Object.entries(dict)) {
        expect(value?.trim().length, `${name}.${key}`).toBeGreaterThan(0);
      }
    }
  });

  test('host settings translations preserve every interpolation parameter', () => {
    const keys = (Object.keys(en) as Array<keyof typeof en>).filter((key) =>
      key.startsWith('host.'),
    );
    const placeholders = (value: string) =>
      (value.match(/\{[A-Za-z][A-Za-z0-9_]*\}/g) ?? []).sort();
    for (const [name, dict] of Object.entries(tables)) {
      for (const key of keys) {
        expect(placeholders(dict[key] ?? ''), `${name}.${key} placeholders`).toEqual(
          placeholders(en[key]),
        );
      }
    }
  });

  test('translations differ from English where a translation exists', () => {
    expect(es['common.copy']).toBe('Copiar');
    expect(ja['common.copy']).toBe('コピー');
    expect(zhHans['common.copy']).toBe('复制');
    expect(zhHant['common.copy']).toBe('複製');
  });
});

describe('languages load on demand', () => {
  test('host strings that arrived before a language are kept when it loads', () => {
    // `settings.title` is host-only: it is not in the guest table on disk, so it
    // can only be here if the earlier host load survived the language load.
    expect(Object.keys(de)).toContain('settings.title');
    expect(Object.keys(de)).toContain('join.title');
  });

  test('a language switch applies once its strings are available and notifies listeners', async () => {
    setLocale('en');
    const seen: string[] = [];
    const stop = onLocaleChange((locale) => seen.push(locale));
    try {
      setLocale('ko');
      await loadLocale('ko');
      await Promise.resolve();
      expect(getLocale()).toBe('ko');
      expect(seen).toEqual(['ko']);
      expect(t('join.title')).toBe(ko['join.title'] as string);
    } finally {
      stop();
      setLocale('en');
    }
  });

  test('the latest choice wins over one still downloading', async () => {
    setLocale('en');
    setLocale('fr');
    setLocale('en');
    await loadLocale('fr');
    await Promise.resolve();
    expect(getLocale()).toBe('en');
    expect(t('join.title')).toBe(en['join.title']);
  });
});
