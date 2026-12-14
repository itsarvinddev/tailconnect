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
import { Button } from '../ui/Button';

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
    <section className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-base font-semibold text-ink">
          {t(mac ? 'host.macLock' : 'host.secureDesktop')}
        </h3>
        <Button disabled={busy} variant="ghost" onClick={() => void refresh()}>
          {t('host.refresh')}
        </Button>
      </div>
      {!status && !message && <p className="text-ink-3">{t('common.loading')}</p>}
      {status && (
        <p className="text-[13px] text-ink-2">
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
          <p className="text-sm text-ink">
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
          {status.hint && (
            <p data-selectable className="text-[13px] text-ink-3">
              {status.hint}
            </p>
          )}
          {showRemoteUnlockSwitch(status) && (
            <div className="space-y-1 border-t border-line pt-3">
              <div className="flex flex-wrap items-center justify-between gap-3 text-sm">
                <span className="font-medium text-ink">{t('host.remoteUnlock')}</span>
                <Button
                  role="switch"
                  aria-checked={unlockEnabled}
                  aria-label={t('host.remoteUnlock')}
                  disabled={busy}
                  onClick={() => void toggleUnlock()}
                  variant={unlockEnabled ? 'primary' : 'quiet'}
                >
                  {t(unlockEnabled ? 'common.on' : 'common.off')}
                </Button>
              </div>
              {!unlockEnabled && (
                <p className="text-[13px] text-ink-2">{t('host.remoteUnlockDescription')}</p>
              )}
              {!unlockEnabled && !status.installed && (
                <p className="text-[13px] text-ink-3">{t('host.serviceConsent')}</p>
              )}
            </div>
          )}
          {status.supported && !status.installed && !switchOwnsSetup && (
            <>
              <label className="flex min-h-11 items-start gap-2 text-sm text-ink-2 [&_input]:mt-1 [&_input]:size-4 [&_input]:shrink-0 [&_input]:accent-accent">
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
              <Button
                disabled={busy || !approved}
                onClick={() => void configure('install')}
                variant="primary"
              >
                {t('host.installService')}
              </Button>
            </>
          )}
          {status.installed && (
            <div className="flex flex-wrap gap-3">
              {status.platform === 'darwin' && (
                <Button disabled={busy} onClick={() => void configure('settings')} variant="ghost">
                  {t('host.openSettings')}
                </Button>
              )}
              <Button disabled={busy} onClick={() => void configure('remove')} variant="quiet">
                {t('host.removeService')}
              </Button>
            </div>
          )}
        </>
      )}
      {message && (
        <p role="status" data-selectable className="text-sm text-ink-2">
          {message}
        </p>
      )}
    </section>
  );
}
