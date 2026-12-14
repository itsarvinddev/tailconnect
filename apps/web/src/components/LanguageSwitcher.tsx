import { ChevronDown, Languages } from 'lucide-react';
import { type LocaleCode, useI18n } from '../lib/i18n';

export interface LanguageSwitcherProps {
  className?: string;
}

export function LanguageSwitcher({ className = '' }: LanguageSwitcherProps) {
  const { locale, setLocale, locales, labels, t } = useI18n();

  return (
    <label
      className={`relative inline-flex max-w-full items-center rounded-full bg-surface-hover text-ink transition-colors duration-150 ease-out hover:bg-surface-active motion-reduce:transition-none ${className}`}
    >
      <Languages className="pointer-events-none absolute left-3.5" size={16} aria-hidden />
      <select
        value={locale}
        aria-label={t('common.language')}
        onChange={(event) => setLocale(event.target.value as LocaleCode)}
        className="h-10 min-w-0 cursor-pointer appearance-none rounded-full bg-transparent px-10 text-sm font-semibold pointer-coarse:min-h-11"
      >
        {locales.map((code) => (
          <option key={code} value={code} lang={code} className="bg-canvas text-ink">
            {labels[code]}
          </option>
        ))}
      </select>
      <ChevronDown className="pointer-events-none absolute right-3.5" size={16} aria-hidden />
    </label>
  );
}
