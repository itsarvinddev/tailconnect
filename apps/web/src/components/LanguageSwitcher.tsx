import { Languages } from 'lucide-react';
import { type LocaleCode, useI18n } from '../lib/i18n';

export interface LanguageSwitcherProps {
  className?: string;
}

/**
 * Compact language picker. The choice is persisted to `localStorage` and
 * broadcast to every mounted component through `useI18n`.
 */
export function LanguageSwitcher({ className = '' }: LanguageSwitcherProps) {
  const { locale, setLocale, locales, labels, t } = useI18n();

  return (
    <label
      className={`inline-flex items-center gap-1.5 rounded-xl border border-slate-800 bg-slate-950 px-2 py-1 text-xs text-slate-300 ${className}`}
    >
      <Languages className="h-3.5 w-3.5 text-slate-400" aria-hidden="true" />
      <span className="sr-only">{t('common.language')}</span>
      <select
        value={locale}
        aria-label={t('common.language')}
        onChange={(event) => setLocale(event.target.value as LocaleCode)}
        className="bg-transparent text-xs text-slate-200 focus:outline-none"
      >
        {locales.map((code) => (
          <option key={code} value={code} className="bg-slate-950 text-slate-100">
            {labels[code]}
          </option>
        ))}
      </select>
    </label>
  );
}
