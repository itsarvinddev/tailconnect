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
      className={`inline-flex h-7 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-2 text-xs text-ink-2 transition hover:bg-surface-hover hover:text-ink ${className}`}
    >
      <Languages className="h-3.5 w-3.5 text-ink-3" aria-hidden="true" />
      <span className="sr-only">{t('common.language')}</span>
      <select
        value={locale}
        aria-label={t('common.language')}
        onChange={(event) => setLocale(event.target.value as LocaleCode)}
        className="cursor-pointer bg-transparent text-xs font-medium text-ink focus:outline-none"
      >
        {locales.map((code) => (
          <option key={code} value={code} className="bg-canvas text-ink">
            {labels[code]}
          </option>
        ))}
      </select>
    </label>
  );
}
