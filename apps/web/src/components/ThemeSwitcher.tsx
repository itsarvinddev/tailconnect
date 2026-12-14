import { Monitor, Moon, Sun } from 'lucide-react';
import { useI18n } from '../lib/i18n';
import { type ThemePreference, useTheme } from '../lib/theme';
import { Segmented } from './ui/Segmented';

export interface ThemeSwitcherProps {
  compact?: boolean;
  className?: string;
}

export function ThemeSwitcher({ compact = false, className = '' }: ThemeSwitcherProps) {
  const { t } = useI18n();
  const { preference, setPreference } = useTheme();
  // Guests only load the base dictionary, which has no light/dark labels.
  const screen = t('stage.screen');
  return (
    <div className={`inline-flex min-w-0 flex-wrap items-center gap-2 ${className}`}>
      {!compact && <span className="text-sm font-semibold">{screen}</span>}
      <Segmented<ThemePreference>
        label={screen}
        compact
        value={preference}
        onChange={setPreference}
        options={[
          { id: 'system', label: t('meet.deviceDefault'), icon: <Monitor aria-hidden size={16} /> },
          { id: 'light', label: `${screen} ☀︎`, icon: <Sun aria-hidden size={16} /> },
          { id: 'dark', label: `${screen} ☾`, icon: <Moon aria-hidden size={16} /> },
        ]}
      />
    </div>
  );
}
