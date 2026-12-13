import type { LocaleCode } from '../lib/i18n';
import type { homeEn } from './homeEn';

type HomeDict = Partial<Record<keyof typeof homeEn, string>>;

// Loaded with the other host-only strings; guest viewers never see the home screen.
export const homeTranslations = {
  de: { 'home.computers': 'Computer' },
  es: { 'home.computers': 'Equipos' },
  fr: { 'home.computers': 'Ordinateurs' },
  ja: { 'home.computers': 'コンピュータ' },
  ko: { 'home.computers': '컴퓨터' },
  pt: { 'home.computers': 'Computadores' },
  'zh-Hans': { 'home.computers': '电脑' },
  'zh-Hant': { 'home.computers': '電腦' },
} satisfies Partial<Record<LocaleCode, HomeDict>>;
