import { useEffect, useState } from 'react';
import { hostServices, type UpdateApplyStatus } from '../../lib/hostServices';
import { type TranslationKey, useHostI18n } from '../../lib/i18n';

export function installReasonKey(code?: string): TranslationKey {
  if (code === 'restart_required') return 'settings.update.restart';
  return 'settings.update.managed';
}

export function installFailureKey(state: string, code?: string): TranslationKey {
  if (state === 'rolled_back') return 'settings.update.rolledBack';
  if (code === 'version_changed') return 'settings.update.versionChanged';
  if (code === 'offline') return 'settings.update.offline';
  if (code === 'timeout') return 'settings.update.timeout';
  if (code === 'bad_signature') return 'settings.update.signature';
  if (code === 'bad_download') return 'settings.update.download';
  return 'settings.update.installFailed';
}

export function UpdateInstallerPanel({ version }: { version: string }) {
  const { t } = useHostI18n();
  const [status, setStatus] = useState<UpdateApplyStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [approved, setApproved] = useState(false);
  const [message, setMessage] = useState('');
  useEffect(() => {
    void version;
    setApproved(false);
  }, [version]);
  useEffect(() => {
    let active = true;
    void hostServices
      .updateStatus()
      .then((next) => {
        if (active) setStatus(next);
      })
      .catch((err) => {
        if (active) setMessage(err instanceof Error ? err.message : String(err));
      });
    return () => {
      active = false;
    };
  }, []);
  const install = async () => {
    if (busy || !approved) return;
    setBusy(true);
    setMessage('');
    try {
      setStatus(await hostServices.installUpdate(version));
    } catch (err) {
      setMessage(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };
  const scheduled = status?.restart_required;
  return (
    <div className="mt-3 space-y-2 border-t border-line pt-3 text-xs">
      {scheduled ? (
        <>
          <p role="status">{t('host.updateRestarting')}</p>
          <button
            type="button"
            className="text-accent-text"
            onClick={() => window.location.reload()}
          >
            {t('host.reloadDashboard')}
          </button>
        </>
      ) : status?.available ? (
        <>
          <label className="flex items-start gap-2 text-ink-2">
            <input
              type="checkbox"
              checked={approved}
              disabled={busy}
              onChange={(e) => setApproved(e.target.checked)}
            />
            {t('host.updateConsent')}
          </label>
          <button
            type="button"
            disabled={busy || !approved}
            className="rounded border border-line-strong px-3 py-1.5 disabled:opacity-50"
            onClick={() => void install()}
          >
            {busy ? t('host.preparingUpdate') : t('host.installUpdate', { version })}
          </button>
        </>
      ) : (
        status?.reason && <p className="text-ink-3">{t(installReasonKey(status.reason_code))}</p>
      )}
      {status && (status.state === 'failed' || status.state === 'rolled_back') && (
        <p role="status" className="text-warn-text">
          {t(installFailureKey(status.state, status.error_code))}
        </p>
      )}
      {message && (
        <p role="status" className="text-warn-text">
          {message}
        </p>
      )}
    </div>
  );
}
