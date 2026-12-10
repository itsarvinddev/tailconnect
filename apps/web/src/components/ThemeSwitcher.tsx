import { Monitor, Moon, Sun } from 'lucide-react';
import { type ThemePreference, useTheme } from '../lib/theme';

const OPTIONS: Array<{ id: ThemePreference; label: string; icon: typeof Moon }> = [
  { id: 'dark', label: 'Dark', icon: Moon },
  { id: 'light', label: 'Light', icon: Sun },
  { id: 'system', label: 'System', icon: Monitor },
];

export interface ThemeSwitcherProps {
  compact?: boolean;
  className?: string;
}

export function ThemeSwitcher({ compact = false, className = '' }: ThemeSwitcherProps) {
  const { preference, setPreference } = useTheme();

  return (
    <fieldset
      aria-label="Theme appearance"
      className={`inline-flex items-center gap-0.5 rounded-[7px] border border-line bg-inset p-0.5 ${className}`}
    >
      {OPTIONS.map(({ id, label, icon: Icon }) => {
        const active = preference === id;
        return (
          <button
            key={id}
            type="button"
            aria-pressed={active}
            title={`${label} theme`}
            onClick={() => setPreference(id)}
            className={`inline-flex items-center justify-center gap-1 rounded-[5px] text-[11px] font-medium transition ${
              compact ? 'h-6 w-6' : 'h-6 px-2'
            } ${active ? 'bg-surface-active text-ink shadow-xs' : 'text-ink-3 hover:text-ink'}`}
          >
            <Icon className="h-3 w-3 shrink-0" aria-hidden="true" />
            {!compact && <span>{label}</span>}
          </button>
        );
      })}
    </fieldset>
  );
}
