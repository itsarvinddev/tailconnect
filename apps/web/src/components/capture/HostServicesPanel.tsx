import { useCallback, useEffect, useState } from 'react';
import { hostServices, type SecureDesktopStatus } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';

export function HostServicesPanel() {
  const { t } = useHostI18n();
  const [status, setStatus] = useState<SecureDesktopStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [approved, setApproved] = useState(false);
  const [message, setMessage] = useState('');
  const refresh = useCallback(async () => {
    try {
      setStatus(await hostServices.secureStatus());
      setMessage('');
    } catch (err) {
      setMessage(err instanceof Error ? err.message : String(err));
    }
  }, []);
  useEffect(() => {
    void refresh();
  }, [refresh]);
  const configure = async (action: 'install' | 'remove' | 'settings') => {
    if (busy || (action === 'install' && !approved)) return;
    setBusy(true);
    setMessage('');
    try {
      setStatus(await hostServices.configureSecureDesktop(action));
      setApproved(false);
    } catch (err) {
      setMessage(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="space-y-3 rounded-md border border-line p-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-xs font-semibold text-ink">{t('host.secureDesktop')}</h3>
        <button
          type="button"
          disabled={busy}
          className="text-xs text-accent-text disabled:opacity-50"
          onClick={() => void refresh()}
        >
          {t('host.refresh')}
        </button>
      </div>
      <p className="text-[11px] text-ink-2">{t('host.secureDescription')}</p>
      {status && (
        <>
          <p className="text-xs text-ink">
            {status.ready
              ? t('host.ready')
              : status.approval_required
                ? t('host.approvalRequired')
                : status.installed
                  ? t('host.notReady')
                  : t('host.notInstalled')}
          </p>
          {status.hint && <p className="text-[11px] text-ink-3">{status.hint}</p>}
          {status.supported && !status.installed && (
            <>
              <label className="flex items-start gap-2 text-[11px] text-ink-2">
                <input
                  type="checkbox"
                  checked={approved}
                  disabled={busy}
                  onChange={(e) => setApproved(e.target.checked)}
                />
                {t('host.serviceConsent')}
              </label>
              <button
                type="button"
                disabled={busy || !approved}
                onClick={() => void configure('install')}
                className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
              >
                {t('host.installService')}
              </button>
            </>
          )}
          {status.installed && (
            <div className="flex flex-wrap gap-3">
              {status.platform === 'darwin' && (
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => void configure('settings')}
                  className="text-xs text-accent-text disabled:opacity-50"
                >
                  {t('host.openSettings')}
                </button>
              )}
              <button
                type="button"
                disabled={busy}
                onClick={() => void configure('remove')}
                className="text-xs text-danger-text disabled:opacity-50"
              >
                {t('host.removeService')}
              </button>
            </div>
          )}
        </>
      )}
      {message && (
        <p role="status" className="text-xs text-ink-2">
          {message}
        </p>
      )}
    </section>
  );
}
