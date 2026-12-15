import { Monitor, Moon, Sun, Trash2 } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { LanguageSwitcher } from '../../components/LanguageSwitcher';
import { PalettePicker } from '../../components/PalettePicker';
import { Button } from '../../components/ui/Button';
import { Segmented } from '../../components/ui/Segmented';
import { SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { Switch } from '../../components/ui/Switch';
import { useHostI18n } from '../../lib/i18n';
import {
  clearLastSeen,
  isLastSeenEnabled,
  listLastSeen,
  setLastSeenEnabled,
  useLastSeenEnabled,
  useLastSeenPictures,
} from '../../lib/lastSeen';
import { type ThemePreference, useTheme } from '../../lib/theme';

export function Appearance() {
  const { t } = useHostI18n();
  const { preference, setPreference } = useTheme();
  const enabled = useLastSeenEnabled();
  const count = useLastSeenPictures().size;
  const [state, setState] = useState<'idle' | 'confirm' | 'working' | 'cleared' | 'error'>('idle');
  const busy = state === 'working';
  const controls = useRef<HTMLDivElement>(null);
  const previous = useRef(state);
  useEffect(() => {
    if (state === 'confirm' || (state === 'idle' && previous.current === 'confirm')) {
      controls.current?.querySelector('button')?.focus();
    }
    previous.current = state;
  }, [state]);

  async function changePictures(next?: boolean) {
    setState('working');
    try {
      if (next === undefined) {
        await clearLastSeen();
        setState((await listLastSeen()).length ? 'error' : 'cleared');
      } else {
        await setLastSeenEnabled(next);
        setState(isLastSeenEnabled() !== next ? 'error' : next || !count ? 'idle' : 'cleared');
      }
    } catch {
      setState('error');
    }
  }

  return (
    <SettingsGroup title={t('settings.appearance')}>
      <SettingRow title={t('settings.mode')}>
        <Segmented<ThemePreference>
          className="@max-[18rem]:[&_svg]:hidden"
          label={t('settings.mode')}
          value={preference}
          onChange={setPreference}
          options={[
            { id: 'system', label: t('settings.system'), icon: <Monitor size={16} aria-hidden /> },
            { id: 'light', label: t('settings.light'), icon: <Sun size={16} aria-hidden /> },
            { id: 'dark', label: t('settings.dark'), icon: <Moon size={16} aria-hidden /> },
          ]}
        />
      </SettingRow>
      <SettingRow title={t('settings.colour')} stacked>
        <PalettePicker />
      </SettingRow>
      <SettingRow title={t('common.language')}>
        <LanguageSwitcher />
      </SettingRow>
      <SettingRow title={t('settings.pictures')} description={t('settings.pictureHint')}>
        <Switch
          label={t('settings.pictures')}
          checked={enabled}
          onChange={changePictures}
          busy={busy}
        />
      </SettingRow>
      <div ref={controls} className="flex flex-wrap items-center justify-between gap-2">
        <span className="tabular-nums text-ink-2">{t('settings.saved', { count })}</span>
        {state === 'confirm' ? (
          <div className="flex flex-wrap items-center gap-2">
            <p role="status">{t('settings.confirm')}</p>
            <Button onClick={() => setState('idle')}>{t('common.cancel')}</Button>
            <Button variant="danger" onClick={() => void changePictures()}>
              {t('settings.delete')}
            </Button>
          </div>
        ) : (
          <Button
            icon={<Trash2 size={16} aria-hidden />}
            disabled={busy || !count}
            onClick={() => setState('confirm')}
          >
            {t('settings.deletePictures')}
          </Button>
        )}
      </div>
      {state === 'cleared' && (
        <p role="status" className="text-live-text">
          {t('settings.cleared')}
        </p>
      )}
      {state === 'error' && (
        <p data-selectable role="alert" className="text-danger-text">
          {t('settings.pictureError')}
        </p>
      )}
    </SettingsGroup>
  );
}
