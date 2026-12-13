import { LockKeyhole, Monitor, Unplug } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Button } from '../../components/ui/Button';
import { ApiError, api, type MacUnlockDevices } from '../../lib/api';
import { type TranslationKey, useHostI18n } from '../../lib/i18n';
import { getApiBasePath } from '../../lib/remoteTarget';
import {
  macViewerFrame,
  macViewerMessage,
  monitorMacViewer,
  type ViewerStatus,
} from './macViewerSession';

export function canShowMacUnlock(hostOS: string | undefined, hostname: string, basePath: string) {
  return (
    /^linux(?:\/[a-z0-9_]+)?$/i.test(hostOS ?? '') &&
    !basePath &&
    ['localhost', '127.0.0.1', '[::1]', '::1'].includes(hostname.toLowerCase())
  );
}

export function macUnlockError(err: unknown): TranslationKey {
  switch (err instanceof ApiError && err.code) {
    case 'mac_unlock_unavailable':
      return 'host.macUnlockUnavailable';
    case 'mac_unlock_busy':
      return 'host.macUnlockBusy';
    case 'mac_unlock_identity':
      return 'host.macUnlockIdentity';
    case 'mac_unlock_viewer':
      return 'host.macUnlockViewer';
    case 'mac_unlock_unreachable':
      return 'host.macUnlockUnreachable';
    case 'mac_unlock_unsupported':
      return 'host.macUnlockUnsupported';
    default:
      return 'host.macUnlockFailed';
  }
}

type MacSession = NonNullable<ReturnType<typeof macViewerFrame>> & {
  name: string;
  ip: string;
};

export function MacSessionPane({
  session,
  warning,
  onDisconnect,
  onFailure,
}: {
  session: MacSession;
  warning: TranslationKey | null;
  onDisconnect: () => void;
  onFailure: () => void;
}) {
  const { t } = useHostI18n();
  const frame = useRef<HTMLIFrameElement>(null);
  const [connected, setConnected] = useState(false);

  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      const message = macViewerMessage(event, session.origin, frame.current?.contentWindow ?? null);
      if (message === 'connected') setConnected(true);
      if (message === 'failed') onFailure();
    };
    window.addEventListener('message', onMessage);
    return () => window.removeEventListener('message', onMessage);
  }, [session.origin, onFailure]);

  return (
    <>
      <header className="flex shrink-0 items-center gap-3 border-b border-line px-3 py-2 sm:px-4">
        <Monitor aria-hidden="true" className="hidden size-5 shrink-0 text-ink-2 sm:block" />
        <div className="min-w-0 flex-1">
          <h3 className="truncate text-sm font-semibold text-ink">
            <bdi>{session.name}</bdi>
          </h3>
          <span data-selectable className="font-mono text-[13px] text-ink-2">
            {session.ip}
          </span>
        </div>
        <span role="status" className="hidden items-center gap-1.5 sm:inline-flex">
          <span
            aria-hidden="true"
            className={`size-2 rounded-full ${connected ? 'bg-live' : 'bg-warn'}`}
          />
          {t(connected ? 'session.connected' : 'host.macUnlockLaunched')}
        </span>
        <Button type="button" onClick={onDisconnect} variant="danger">
          <Unplug className="size-4" aria-hidden="true" />
          {t('host.macViewerDisconnect')}
        </Button>
      </header>
      <iframe
        ref={frame}
        src={session.src}
        title={t('host.macUnlock')}
        sandbox="allow-scripts allow-same-origin"
        allow="clipboard-read 'none'; clipboard-write 'none'; camera 'none'; microphone 'none'; display-capture 'none'; geolocation 'none'"
        referrerPolicy="no-referrer"
        className="min-h-0 w-full flex-1 border-0 bg-stage"
      />
      <footer className="shrink-0 border-t border-line px-3 py-2 text-center text-sm text-ink-2">
        {warning && (
          <p role="alert" data-selectable className="text-warn-text">
            {t(warning)}
          </p>
        )}
        {t('host.macViewerRelock')}
      </footer>
    </>
  );
}

export function MacUnlockAction({ busy }: { busy: boolean }) {
  const { t } = useHostI18n();
  const dialog = useRef<HTMLDialogElement>(null);
  const pendingRequest = useRef<AbortController | null>(null);
  const [devices, setDevices] = useState<MacUnlockDevices['devices'] | null>(null);
  const [selected, setSelected] = useState('');
  const [problem, setProblem] = useState<TranslationKey | null>(null);
  const [launching, setLaunching] = useState(false);
  const [viewer, setViewer] = useState<ViewerStatus>('idle');
  const [session, setSession] = useState<MacSession | null>(null);
  const [viewerSeen, setViewerSeen] = useState(false);
  const [monitor] = useState(() =>
    monitorMacViewer((status) => {
      setViewer(status);
      if (status === 'idle') setSession(null);
      else {
        setViewerSeen(true);
        setDevices(null);
        setSelected('');
      }
    }),
  );
  const active = viewer !== 'idle';
  const pending = launching || viewer === 'disconnecting';
  const blocked = busy && !active;
  const statusWarning =
    viewer === 'disconnectFailed'
      ? 'host.macViewerDisconnectFailed'
      : viewer === 'checkingFailed'
        ? 'host.macViewerStatusFailed'
        : null;
  const title = t(active && !statusWarning ? 'host.macViewerOpen' : 'host.macUnlock');

  useEffect(() => {
    void monitor.refresh();
    return () => {
      monitor.cancel();
      pendingRequest.current?.abort();
    };
  }, [monitor]);

  const discover = async () => {
    if (blocked || pending || getApiBasePath()) return;
    pendingRequest.current?.abort();
    const request = new AbortController();
    pendingRequest.current = request;
    setViewerSeen(active);
    setProblem(null);
    setDevices(null);
    setSelected('');
    if (!dialog.current?.open) dialog.current?.showModal();
    const current = await monitor.refresh();
    if (request.signal.aborted || active || current === true || current === undefined) return;
    if (current === null) {
      setProblem('host.macViewerStatusFailed');
      return;
    }
    try {
      const result = await api.getMacUnlockDevices(request.signal);
      if (request.signal.aborted) return;
      if (!result.viewer_available) setProblem('host.macUnlockViewer');
      else if (!result.devices?.length) setProblem('host.macUnlockEmpty');
      else setDevices(result.devices);
    } catch (err) {
      if (!request.signal.aborted) setProblem(macUnlockError(err));
    }
  };

  const launch = async () => {
    if (busy || pending || viewerSeen || problem || getApiBasePath()) return;
    const device = devices?.find((item) => item.id === selected);
    if (!selected || !device) return;
    const request = new AbortController();
    pendingRequest.current = request;
    setLaunching(true);
    try {
      const result = await api.launchMacViewer(selected, request.signal);
      if (request.signal.aborted || !dialog.current?.open || getApiBasePath()) return;
      const frame = macViewerFrame(result, window.location.origin);
      if (!frame) throw new Error('Invalid local session');
      setSession({ ...frame, name: device.name, ip: device.ip });
      void monitor.launched();
    } catch (err) {
      if (request.signal.aborted) return;
      setProblem(macUnlockError(err));
      // Startup may have succeeded even if its one-time reply was lost.
      void monitor.refresh();
    } finally {
      setLaunching(false);
    }
  };

  const disconnect = () => {
    // Detach the private frame even if the server's reply is lost.
    setSession(null);
    void monitor.disconnect();
  };
  const failSession = useCallback(() => {
    setSession(null);
    setProblem('host.macViewerSignInFailed');
    void monitor.refresh();
  }, [monitor]);

  const sessionWarning = statusWarning ?? problem;
  const warning = busy ? 'host.macUnlockBusy' : problem;
  return (
    <>
      <Button
        type="button"
        aria-haspopup="dialog"
        disabled={blocked}
        title={blocked ? t('host.macUnlockBusy') : undefined}
        onClick={() => void discover()}
        variant="quiet"
      >
        {active ? (
          <span
            aria-hidden="true"
            className={`h-2 w-2 rounded-full ${statusWarning ? 'bg-warn' : 'bg-live'}`}
          />
        ) : (
          <LockKeyhole className="size-4" aria-hidden="true" />
        )}
        {title}
      </Button>
      {blocked && <span className="text-sm text-ink-3">{t('host.macUnlockBusy')}</span>}
      <dialog
        ref={dialog}
        aria-label={title}
        className={`shadow-dock m-auto rounded-card bg-surface text-sm text-ink-2 backdrop:bg-stage/60 ${
          session
            ? 'h-[calc(100dvh-1rem)] max-h-none w-[calc(100vw-1rem)] max-w-none flex-col overflow-hidden open:flex'
            : 'w-[calc(100%-2rem)] max-w-md space-y-4 p-5'
        }`}
        onCancel={(event) => {
          if (session || pending) event.preventDefault();
        }}
        onClose={(event) => {
          if (event.currentTarget.open) return;
          pendingRequest.current?.abort();
          setSession(null);
          setDevices(null);
          setSelected('');
        }}
      >
        {session ? (
          <MacSessionPane
            session={session}
            warning={statusWarning}
            onDisconnect={disconnect}
            onFailure={failSession}
          />
        ) : (
          <>
            <h3 className="font-display text-xl font-bold text-ink">{title}</h3>
            {active ? (
              <>
                {sessionWarning ? (
                  <p role="alert" data-selectable className="text-warn-text">
                    {t(sessionWarning)}
                  </p>
                ) : (
                  <p role="status">
                    {t(viewer === 'disconnecting' ? 'common.loading' : 'host.macViewerElsewhere')}
                  </p>
                )}
                <p>{t('host.macViewerRelock')}</p>
              </>
            ) : warning ? (
              <p role="alert" data-selectable className="text-warn-text">
                {t(warning)}
                {warning === 'host.macUnlockUnsupported' && ` ${t('host.macUnlockSetup')}`}
              </p>
            ) : viewerSeen ? (
              <p role="status">{t('host.macViewerClosed')}</p>
            ) : !devices ? (
              <p role="status">{t('common.loading')}</p>
            ) : (
              <>
                <fieldset disabled={launching}>
                  <legend className="mb-2 font-medium text-ink">{t('host.macUnlockChoose')}</legend>
                  <div className="max-h-44 space-y-1 overflow-y-auto">
                    {devices.map((device) => (
                      <label
                        key={device.id}
                        className="flex cursor-pointer items-center gap-3 rounded-xl bg-inset px-3 py-2 hover:bg-surface-hover has-checked:bg-accent-soft"
                      >
                        <input
                          type="radio"
                          name="mac-unlock-device"
                          checked={selected === device.id}
                          onChange={() => setSelected(device.id)}
                        />
                        <span className="min-w-0">
                          <bdi className="block break-all font-medium text-ink">{device.name}</bdi>
                          <span data-selectable className="break-all font-mono">
                            {device.ip}
                          </span>
                        </span>
                      </label>
                    ))}
                  </div>
                </fieldset>
                <p>{t('host.macUnlockSetup')}</p>
                <p>{t('host.macUnlockPrivacy')}</p>
              </>
            )}
            <div className="flex flex-wrap justify-end gap-2">
              <Button
                type="button"
                disabled={pending}
                onClick={() => dialog.current?.close()}
                variant="quiet"
              >
                {t('common.close')}
              </Button>
              {active && (
                <Button type="button" disabled={pending} onClick={disconnect} variant="danger">
                  {t(pending ? 'common.loading' : 'host.macViewerDisconnect')}
                </Button>
              )}
              {!busy && !active && (problem || devices) && (
                <Button
                  type="button"
                  disabled={launching || (!problem && !selected)}
                  onClick={() => void (problem ? discover() : launch())}
                  variant="primary"
                >
                  {!problem && <Monitor className="size-4" aria-hidden="true" />}
                  {t(
                    problem ? 'common.retry' : launching ? 'common.loading' : 'host.macUnlockOpen',
                  )}
                </Button>
              )}
            </div>
          </>
        )}
      </dialog>
    </>
  );
}
