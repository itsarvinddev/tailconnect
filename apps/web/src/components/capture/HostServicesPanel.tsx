import { useCallback, useEffect, useRef, useState } from 'react';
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
import { Switch } from '../ui/Switch';

export function HostServicesPanel() {
  const { t } = useHostI18n();
  const [status, setStatus] = useState<SecureDesktopStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  const request = useRef(0);
  const update = useCallback(async (actions: SecureDesktopAction[] = []) => {
    const id = ++request.current;
    setBusy(true);
    setMessage('');
    try {
      let next: SecureDesktopStatus | undefined;
      for (const action of actions) {
        next = await hostServices.configureSecureDesktop(action);
      }
      next ??= await hostServices.secureStatus();
      if (request.current === id) setStatus(next);
    } catch (err) {
      // A failed write can still change the running switch or install a helper.
      // Re-read the effective state without clearing the action's error.
      const current = actions.length ? await hostServices.secureStatus().catch(() => null) : null;
      if (request.current === id) {
        setStatus(current);
        setMessage(err instanceof Error ? err.message : String(err));
      }
    } finally {
      if (request.current === id) setBusy(false);
    }
  }, []);
  useEffect(() => {
    void update();
    return () => {
      request.current++;
    };
  }, [update]);
  return (
    <section className="space-y-3" aria-busy={busy}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-base font-semibold text-ink">
          {t(
            status?.platform === 'darwin'
              ? 'host.macLock'
              : status?.platform === 'linux'
                ? 'host.linuxLock'
                : 'host.secureDesktop',
          )}
        </h3>
        <Button disabled={busy} variant="ghost" onClick={() => void update()}>
          {t('host.refresh')}
        </Button>
      </div>
      {!status && !message && <p className="text-ink-3">{t('common.loading')}</p>}
      {status && <HostServiceControls status={status} busy={busy} onConfigure={update} />}
      {message && (
        <p
          role="alert"
          data-selectable
          className="text-sm text-danger-text [overflow-wrap:anywhere]"
        >
          {message}
        </p>
      )}
    </section>
  );
}

function readinessLabel(status: SecureDesktopStatus) {
  if (!status.supported) return 'host.controlUnavailable';
  const mode = activeLockedControl(status);
  if (mode === 'full' && status.remote_unlock_enabled) return 'host.remoteUnlockActive';
  if (mode === 'pointer' && status.platform === 'darwin') return 'host.pointerActive';
  if (status.ready) return 'host.ready';
  if (status.approval_required) return 'host.approvalRequired';
  if (status.platform === 'linux') return 'host.controlUnavailable';
  return status.installed ? 'host.notReady' : 'host.notInstalled';
}

export function HostServiceControls({
  status,
  busy,
  onConfigure,
}: {
  status: SecureDesktopStatus;
  busy: boolean;
  onConfigure: (actions: SecureDesktopAction[]) => void;
}) {
  const { t } = useHostI18n();
  const [approved, setApproved] = useState(false);
  const mac = status.platform === 'darwin';
  const windows = status.platform === 'windows';
  const unlockEnabled = status.remote_unlock_enabled === true;
  const showSwitch = showRemoteUnlockSwitch(status);
  const actions = remoteUnlockSwitchActions(status);
  const showInstaller = status.supported && !status.installed && (windows || (mac && !showSwitch));
  const description = mac
    ? unlockEnabled
      ? 'host.remoteUnlockDescription'
      : 'host.macLockDescription'
    : status.platform === 'linux'
      ? 'host.linuxUnlockDescription'
      : windows && status.remote_unlock_supported
        ? 'host.windowsUnlockDescription'
        : 'host.secureDescription';

  return (
    <>
      {status.supported && <p className="text-[13px] text-ink-2">{t(description)}</p>}
      <p role="status" className="text-sm font-medium text-ink">
        {t(readinessLabel(status))}
      </p>
      {status.hint && (
        <p data-selectable className="text-[13px] text-ink-3 [overflow-wrap:anywhere]">
          {status.hint}
        </p>
      )}
      {showSwitch && (
        <div className="space-y-1 border-t border-line pt-3">
          <div className="flex flex-wrap items-center justify-between gap-3 text-sm">
            <span className="font-medium text-ink">{t('host.remoteUnlock')}</span>
            <Switch
              checked={unlockEnabled}
              label={t('host.remoteUnlock')}
              disabled={busy || !actions.length}
              onChange={() => onConfigure(actions)}
            />
          </div>
          {mac && !unlockEnabled && (
            <p className="text-[13px] text-ink-2">{t('host.remoteUnlockDescription')}</p>
          )}
          {mac && !unlockEnabled && !status.installed && (
            <p className="text-[13px] text-ink-3">{t('host.serviceConsent')}</p>
          )}
        </div>
      )}
      {showInstaller && (
        <>
          <label className="flex min-h-11 items-start gap-2 text-sm text-ink-2 [&_input]:mt-1 [&_input]:size-4 [&_input]:shrink-0 [&_input]:accent-accent">
            <input
              type="checkbox"
              checked={approved}
              disabled={busy}
              onChange={(e) => setApproved(e.target.checked)}
            />
            {t(windows ? 'host.serviceConsentWindows' : 'host.serviceConsent')}
          </label>
          <Button
            disabled={busy || !approved}
            onClick={() => {
              if (!approved || busy) return;
              setApproved(false);
              onConfigure(['install']);
            }}
            variant="primary"
          >
            {t('host.installService')}
          </Button>
        </>
      )}
      {(mac || windows) && status.installed && (
        <div className="flex flex-wrap gap-3">
          {mac && (
            <Button disabled={busy} onClick={() => onConfigure(['settings'])} variant="ghost">
              {t('host.openSettings')}
            </Button>
          )}
          <Button disabled={busy} onClick={() => onConfigure(['remove'])} variant="quiet">
            {t('host.removeService')}
          </Button>
        </div>
      )}
    </>
  );
}
