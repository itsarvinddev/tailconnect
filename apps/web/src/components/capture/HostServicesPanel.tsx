import { useCallback, useEffect, useState } from 'react';
import {
  activeLockedControl,
  hostServices,
  remoteUnlockSwitchActions,
  type SecureDesktopAction,
  type SecureDesktopStatus,
  showRemoteUnlockSwitch,
} from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';

export function HostServicesPanel() {
  const { t } = useHostI18n();
  const [status, setStatus] = useState<SecureDesktopStatus | null>(null);
  const mac = status?.platform === 'darwin';
  const unlockEnabled = status?.remote_unlock_enabled === true;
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
  const configure = async (action: SecureDesktopAction) => {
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
  // One switch is the whole Mac setup: it installs the service if needed.
  const toggleUnlock = async () => {
    if (busy || !status) return;
    setBusy(true);
    setMessage('');
    try {
      for (const action of remoteUnlockSwitchActions(status)) {
        setStatus(await hostServices.configureSecureDesktop(action));
      }
    } catch (err) {
      setMessage(err instanceof Error ? err.message : String(err));
      void refresh();
    } finally {
      setBusy(false);
    }
  };
  const switchOwnsSetup = showRemoteUnlockSwitch(status);
  return (
    <section className="space-y-3 rounded-md border border-line p-3">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-xs font-semibold text-ink">
          {t(mac ? 'host.macLock' : 'host.secureDesktop')}
        </h3>
        <button
          type="button"
          disabled={busy}
          className="text-xs text-accent-text disabled:opacity-50"
          onClick={() => void refresh()}
        >
          {t('host.refresh')}
        </button>
      </div>
      {status && (
        <p className="text-[11px] text-ink-2">
          {t(
            mac
              ? unlockEnabled
                ? 'host.remoteUnlockDescription'
                : 'host.macLockDescription'
              : 'host.secureDescription',
          )}
        </p>
      )}
      {status && (
        <>
          <p className="text-xs text-ink">
            {mac && activeLockedControl(status) === 'full'
              ? t('host.remoteUnlockActive')
              : mac && activeLockedControl(status) === 'pointer'
                ? t('host.pointerActive')
                : status.ready
                  ? t('host.ready')
                  : status.approval_required
                    ? t('host.approvalRequired')
                    : status.installed
                      ? t('host.notReady')
                      : t('host.notInstalled')}
          </p>
          {status.hint && <p className="text-[11px] text-ink-3">{status.hint}</p>}
          {showRemoteUnlockSwitch(status) && (
            <div className="space-y-1 border-t border-line pt-3">
              <div className="flex items-center justify-between gap-3 text-xs">
                <span className="font-medium text-ink">{t('host.remoteUnlock')}</span>
                <button
                  type="button"
                  role="switch"
                  aria-checked={unlockEnabled}
                  aria-label={t('host.remoteUnlock')}
                  disabled={busy}
                  onClick={() => void toggleUnlock()}
                  className={`relative h-[18px] w-8 shrink-0 rounded-full border transition disabled:opacity-45 ${
                    unlockEnabled
                      ? 'border-accent bg-accent'
                      : 'border-line-strong bg-surface-active'
                  }`}
                >
                  <span
                    className={`block h-3 w-3 rounded-full bg-white transition-transform ${
                      unlockEnabled ? 'translate-x-3.5' : 'translate-x-0.5'
                    }`}
                  />
                </button>
              </div>
              {!unlockEnabled && (
                <p className="text-[11px] text-ink-2">{t('host.remoteUnlockDescription')}</p>
              )}
              {!unlockEnabled && !status.installed && (
                <p className="text-[11px] text-ink-3">{t('host.serviceConsent')}</p>
              )}
            </div>
          )}
          {status.supported && !status.installed && !switchOwnsSetup && (
            <>
              <label className="flex items-start gap-2 text-[11px] text-ink-2">
                <input
                  type="checkbox"
                  checked={approved}
                  disabled={busy}
                  onChange={(e) => setApproved(e.target.checked)}
                />
                {t(
                  status.platform === 'windows'
                    ? 'host.serviceConsentWindows'
                    : 'host.serviceConsent',
                )}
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
