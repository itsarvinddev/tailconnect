import { useEffect, useState } from 'react';
import { hostServices, type UpdateApplyStatus } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';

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
        status?.reason && <p className="text-ink-3">{status.reason}</p>
      )}
      {status?.error && (
        <p role="status" className="text-warn-text">
          {status.error}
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
