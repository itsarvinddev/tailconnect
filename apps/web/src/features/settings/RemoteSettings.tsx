import type {
  CaptureStatusResponse,
  PreferredVideoCodec,
  SystemReadinessResponse,
} from '@tailconnect/protocol';
import { useEffect, useMemo, useState } from 'react';
import { Segmented } from '../../components/ui/Segmented';
import { fieldClass, SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { Switch } from '../../components/ui/Switch';
import { useHostI18n } from '../../lib/i18n';
import {
  type DynamicRangeMode,
  loadRemoteControlPrefs,
  saveDynamicRangePref,
  saveMapCrossOSModifiersPref,
  saveNativeResolutionPref,
  savePreferredCodecPref,
  saveShowHostCursorPref,
  subscribeRemoteControlPrefs,
} from '../../lib/remotePrefs';
import { detectViewerVideoCapabilities } from '../../lib/sdp';

function Capability({ supported, label }: { supported: boolean; label: string }) {
  return (
    <span
      className={`rounded-full px-3 py-1.5 text-[13px] font-medium ${supported ? 'bg-live-soft text-live-text' : 'bg-inset text-ink-2'}`}
    >
      {label}
    </span>
  );
}

export function RemoteSettings({
  active,
  readiness,
  captureStatus,
}: {
  active: string;
  readiness: SystemReadinessResponse | null;
  captureStatus: CaptureStatusResponse | null;
}) {
  const { t } = useHostI18n();
  const [remotePrefs, setRemotePrefs] = useState(loadRemoteControlPrefs);
  const caps = useMemo(() => detectViewerVideoCapabilities(), []);
  const hdr = caps.supportsDisplayHDR && caps.supportsHEVCMain10;
  useEffect(() => subscribeRemoteControlPrefs(setRemotePrefs), []);
  if (active === 'remote')
    return (
      <SettingsGroup title={t('settings.remote')}>
        <SettingRow title={t('settings.cursor')} description={t('settings.cursorHint')}>
          <Switch
            label={t('settings.cursor')}
            checked={remotePrefs.showHostCursor}
            onChange={saveShowHostCursorPref}
          />
        </SettingRow>
        <SettingRow title={t('settings.shortcuts')} description={t('settings.shortcutsHint')}>
          <Switch
            label={t('settings.shortcuts')}
            checked={remotePrefs.mapCrossOSModifiers}
            onChange={saveMapCrossOSModifiersPref}
          />
        </SettingRow>
        <SettingRow title={t('settings.panic')} description={t('settings.panicHint')}>
          <kbd
            data-selectable
            className="block rounded-full bg-inset px-4 py-2.5 font-sans text-sm font-semibold tabular-nums"
          >
            {readiness?.panic_hotkey || t('settings.hotkey')}
          </kbd>
        </SettingRow>
      </SettingsGroup>
    );
  if (active !== 'quality') return null;
  return (
    <SettingsGroup title={t('settings.quality')}>
      <SettingRow title={t('settings.resolution')} description={t('settings.resolutionHint')}>
        <Switch
          label={t('settings.resolution')}
          checked={remotePrefs.nativeResolution}
          onChange={saveNativeResolutionPref}
        />
      </SettingRow>
      <SettingRow title={t('settings.codec')} description={t('settings.codecHint')}>
        <select
          className={`${fieldClass} pr-3`}
          aria-label={t('settings.codec')}
          value={remotePrefs.preferredCodec}
          onChange={(e) => savePreferredCodecPref(e.target.value as PreferredVideoCodec)}
        >
          <option value="auto">{t('quality.auto')}</option>
          <option value="h265">{t('settings.hevc')}</option>
          <option value="h264">{t('settings.avc')}</option>
        </select>
      </SettingRow>
      <SettingRow title={t('host.dynamicRange')} description={t('settings.hdrHint')}>
        <Segmented<DynamicRangeMode>
          label={t('host.dynamicRange')}
          value={remotePrefs.dynamicRange}
          onChange={saveDynamicRangePref}
          options={[
            { id: 'sdr', label: t('host.dynamicRangeSdr') },
            { id: 'auto', label: t('host.dynamicRangeAuto') },
            { id: 'hdr', label: t('host.dynamicRangeHdr') },
          ]}
        />
      </SettingRow>
      <div className="flex flex-wrap gap-2">
        <Capability
          supported={caps.supportsHEVC}
          label={t(caps.supportsHEVC ? 'settings.hevc' : 'settings.avc')}
        />
        <Capability supported={hdr} label={t(hdr ? 'settings.hdr' : 'settings.sdr')} />
        {captureStatus && (
          <Capability
            supported={Boolean(captureStatus.hdr_supported)}
            label={t(
              captureStatus.hdr_supported
                ? 'host.dynamicRangeHostSupported'
                : 'host.dynamicRangeHostUnsupported',
            )}
          />
        )}
      </div>
    </SettingsGroup>
  );
}
