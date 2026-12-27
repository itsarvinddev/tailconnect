import type { HealthResponse, UpdateCheckResponse } from '@tailconnect/protocol';
import { Download, RefreshCw } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { UpdateInstallerPanel } from '../../components/capture/UpdateInstallerPanel';
import { ActionError } from '../../components/ui/ActionError';
import { Button, buttonClass } from '../../components/ui/Button';
import { SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { useSettingsData } from '../../components/ui/useSettingsData';
import { api } from '../../lib/api';
import { type TranslationKey, useHostI18n } from '../../lib/i18n';
import { resolveApiPath } from '../../lib/remoteTarget';

import { CapturePanel } from './CapturePanel';

const CHECK_FAILURES: Record<string, TranslationKey> = {
  offline: 'settings.update.offline',
  timeout: 'settings.update.timeout',
  secure_connection: 'settings.update.secure',
  not_found: 'settings.update.notFound',
  rate_limited: 'settings.update.rateLimited',
  server_error: 'settings.update.server',
  bad_signature: 'settings.update.signature',
  bad_manifest: 'settings.update.manifest',
  bad_download: 'settings.update.download',
};

export function checkFailureKey(code?: string): TranslationKey {
  return (code && CHECK_FAILURES[code]) || 'settings.checkError';
}

export function UpdateCheckFailure({
  info,
  retry,
}: {
  info: UpdateCheckResponse;
  retry: () => void;
}) {
  const { t } = useHostI18n();
  return (
    <ActionError
      message={t(checkFailureKey(info.error_code))}
      detail={info.error_detail}
      retry={retry}
    />
  );
}

export function Updates({ active, health }: { active: boolean; health: HealthResponse | null }) {
  const { t, locale } = useHostI18n();
  const [updateInfo, setUpdateInfo] = useState<UpdateCheckResponse | null>(null);
  const [checkingUpdate, setCheckingUpdate] = useState(false);
  const checkingUpdateRef = useRef(false);
  const autoCheckedRef = useRef(false);
  const {
    value: df3Status,
    setValue: setDf3Status,
    refresh: loadDf3,
    loading,
    failed,
  } = useSettingsData(api.getDeepFilterNet3Status);
  const [df3Busy, setDf3Busy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  useEffect(() => {
    if (!df3Busy && !df3Status?.installing) return;
    const timer = window.setInterval(() => void loadDf3(), 600);
    return () => window.clearInterval(timer);
  }, [df3Busy, df3Status?.installing, loadDf3]);

  const handleInstallDf3 = async () => {
    if (df3Busy) return;
    setDf3Busy(true);
    setError(null);
    try {
      const next = await api.installDeepFilterNet3();
      setDf3Status(next);
    } catch (err) {
      setError(err ?? true);
    } finally {
      setDf3Busy(false);
    }
  };

  const handleRemoveDf3 = async () => {
    if (df3Busy) return;
    setDf3Busy(true);
    setError(null);
    try {
      setDf3Status(await api.removeDeepFilterNet3());
    } catch (err) {
      setError(err ?? true);
    } finally {
      setDf3Busy(false);
    }
  };

  const checkUpdates = useCallback(
    async (force: boolean) => {
      if (checkingUpdateRef.current) return;
      checkingUpdateRef.current = true;
      setCheckingUpdate(true);
      try {
        const res = await api.checkForUpdates(force);
        setUpdateInfo(res);
      } catch {
        setUpdateInfo({
          current_version: health?.version ?? t('settings.unknown'),
          update_available: false,
          disabled: false,
          checked_at: new Date().toISOString(),
          error: t('settings.checkError'),
        });
      } finally {
        checkingUpdateRef.current = false;
        setCheckingUpdate(false);
      }
    },
    [health?.version, t],
  );

  const handleCheckUpdates = () => checkUpdates(true);

  useEffect(() => {
    if (!active) {
      autoCheckedRef.current = false;
      if (updateInfo?.error) setUpdateInfo(null);
      return;
    }
    if (updateInfo || autoCheckedRef.current) return;
    autoCheckedRef.current = true;
    void checkUpdates(false);
  }, [active, updateInfo, checkUpdates]);

  if (!active) return null;
  const progress =
    df3Status && df3Status.total_bytes > 0
      ? Math.min(100, Math.round((df3Status.downloaded_bytes / df3Status.total_bytes) * 100))
      : 0;
  const installing = df3Busy || df3Status?.installing;
  const available = updateInfo?.update_available && !updateInfo.error && !updateInfo.disabled;
  return (
    <>
      <SettingsGroup title={t('settings.updates')}>
        <SettingRow
          title={t('settings.version')}
          description={
            <span data-selectable className="tabular-nums">
              {health
                ? [health.version, health.host_os].filter(Boolean).join(' · ')
                : t('settings.unknown')}
            </span>
          }
        >
          <Button
            variant="primary"
            disabled={checkingUpdate}
            icon={
              <RefreshCw
                size={16}
                aria-hidden
                className={checkingUpdate ? 'motion-safe:animate-spin' : ''}
              />
            }
            onClick={handleCheckUpdates}
          >
            {t(checkingUpdate ? 'settings.checking' : 'settings.check')}
          </Button>
        </SettingRow>
        {updateInfo &&
          !checkingUpdate &&
          (updateInfo.disabled ? (
            <p data-selectable className="text-ink-2">
              {t('settings.updateDisabled')}
            </p>
          ) : updateInfo.error ? (
            <UpdateCheckFailure info={updateInfo} retry={() => void handleCheckUpdates()} />
          ) : available ? (
            <SettingRow
              title={
                <span role="status" data-selectable className="text-live-text tabular-nums">
                  {t('settings.available', { version: updateInfo.latest_version ?? '' })}
                </span>
              }
              description={
                <span data-selectable className="tabular-nums">
                  {updateInfo.artifact_name}{' '}
                  {updateInfo.artifact_sha256 &&
                    t('settings.sha', { hash: updateInfo.artifact_sha256 })}
                </span>
              }
            >
              {updateInfo.download_url && (
                <a
                  href={resolveApiPath('/api/system/update/download')}
                  target="_blank"
                  rel="noreferrer"
                  className={buttonClass({
                    className:
                      'max-w-full whitespace-normal! h-auto! min-h-10 py-2 pointer-coarse:min-h-11 motion-reduce:transition-none',
                  })}
                >
                  <Download size={16} aria-hidden />
                  {t('host.downloadVerified')}
                </a>
              )}
            </SettingRow>
          ) : (
            <p data-selectable role="status" className="text-live-text tabular-nums">
              {t('settings.current', {
                version: updateInfo.latest_version ?? updateInfo.current_version,
              })}
            </p>
          ))}
      </SettingsGroup>
      {available && updateInfo.latest_version && (
        <CapturePanel title={t('settings.installUpdate')}>
          <UpdateInstallerPanel version={updateInfo.latest_version} />
        </CapturePanel>
      )}
      <SettingsGroup title={t('settings.voice')}>
        {failed && <ActionError message={t('settings.loadError')} retry={loadDf3} />}
        {!df3Status && loading && <p role="status">{t('common.loading')}</p>}
        {df3Status && (
          <>
            <SettingRow
              title={t('meet.noise.ultra')}
              description={
                <>
                  <p>{t('settings.voiceHint')}</p>
                  <p data-selectable className="mt-1 tabular-nums">
                    {df3Status.license} ·{' '}
                    {new Intl.NumberFormat(locale, {
                      style: 'unit',
                      unit: 'megabyte',
                      maximumFractionDigits: 1,
                    }).format(df3Status.total_bytes / (1024 * 1024))}
                  </p>
                </>
              }
            >
              {df3Status.installed ? (
                <div className="flex flex-wrap items-center gap-3">
                  <span className="text-live-text">{t('settings.installed')}</span>
                  <Button disabled={df3Busy} onClick={handleRemoveDf3}>
                    {df3Busy ? t('common.loading') : t('settings.remove')}
                  </Button>
                </div>
              ) : (
                <Button
                  disabled={installing}
                  onClick={handleInstallDf3}
                  icon={<Download size={16} aria-hidden />}
                >
                  {installing
                    ? t('settings.installing', { progress })
                    : t('meet.noise.ultraInstall')}
                </Button>
              )}
            </SettingRow>
            {installing && df3Status.total_bytes > 0 && (
              <progress
                value={progress}
                max={100}
                className="h-2 w-full accent-accent"
                aria-label={t('settings.voice')}
              />
            )}
          </>
        )}
        {(error !== null || df3Status?.error) && !installing && (
          <ActionError message={t('settings.changeError')} detail={error} />
        )}
      </SettingsGroup>
    </>
  );
}
