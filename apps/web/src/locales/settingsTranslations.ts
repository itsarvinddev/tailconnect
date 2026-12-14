import type { LocaleCode } from '../lib/i18n';
import type { settingsEn } from './settingsEn';

type SettingsDict = Partial<Record<keyof typeof settingsEn, string>>;

// Loaded with the other host-only strings.
export const settingsTranslations = {
  de: { 'settings.title': 'Einstellungen' },
  es: { 'settings.title': 'Ajustes' },
  fr: { 'settings.title': 'Réglages' },
  ja: { 'settings.title': '設定' },
  ko: { 'settings.title': '설정' },
  pt: { 'settings.title': 'Ajustes' },
  'zh-Hans': { 'settings.title': '设置' },
  'zh-Hant': { 'settings.title': '設定' },
} satisfies Partial<Record<LocaleCode, SettingsDict>>;
