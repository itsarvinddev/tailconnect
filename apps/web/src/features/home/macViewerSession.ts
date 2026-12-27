import { api, type MacViewerLaunch } from '../../lib/api';

const LOOPBACK_VIEWER_ORIGIN_RE = /^http:\/\/127\.0\.0\.1:([1-9]\d{3,4})$/;
const VIEWER_TICKET_RE = /^[A-Za-z0-9_-]{43}$/;
const MIN_UNPRIVILEGED_PORT = 1024;
const MAX_PORT = 65535;

export function macViewerFrame(result: MacViewerLaunch, dashboardOrigin: string) {
  if (result?.launched !== true) return null;
  const { viewer_origin: origin, ticket } = result;
  if (typeof origin !== 'string' || typeof ticket !== 'string') return null;
  const port = LOOPBACK_VIEWER_ORIGIN_RE.exec(origin)?.[1];
  const portNum = Number(port);
  if (!port || portNum < MIN_UNPRIVILEGED_PORT || portNum > MAX_PORT) return null;
  const sharesDashboardOrigin = new URL(dashboardOrigin).port === port;
  if (sharesDashboardOrigin || !VIEWER_TICKET_RE.test(ticket)) return null;
  return { origin, src: `${origin}/#${ticket}` };
}

export function macViewerMessage(event: MessageEvent, origin: string, frame: Window | null) {
  if (!frame || event.source !== frame || event.origin !== origin) return;
  if (event.data === 'tailconnect:connected') return 'connected';
  if (event.data === 'tailconnect:failed') return 'failed';
}

export type ViewerStatus =
  'idle' | 'open' | 'checkingFailed' | 'disconnecting' | 'disconnectFailed';

export function monitorMacViewer(
  onStatus: (status: ViewerStatus) => void,
  client: Pick<typeof api, 'getMacViewerSession' | 'disconnectMacViewer'> = api,
) {
  let request: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let status: ViewerStatus = 'idle';

  function cancel() {
    clearTimeout(timer);
    request?.abort();
  }

  function update(next: ViewerStatus) {
    status = next;
    onStatus(status);
  }

  async function refresh(disconnect = false) {
    if (status === 'disconnecting') return;
    cancel();
    const controller = new AbortController();
    request = controller;
    if (disconnect) update('disconnecting');
    try {
      const result = disconnect
        ? await client.disconnectMacViewer(controller.signal)
        : await client.getMacViewerSession(controller.signal);
      if (controller.signal.aborted) return;
      if (typeof result.active !== 'boolean') throw new Error('invalid viewer status');
      if (!result.active) update('idle');
      else if (disconnect || status === 'disconnectFailed') update('disconnectFailed');
      else update('open');
      return result.active;
    } catch {
      if (controller.signal.aborted) return;
      if (disconnect) update('disconnectFailed');
      else if (status !== 'idle') update('checkingFailed');
      return null;
    } finally {
      if (!controller.signal.aborted && status !== 'idle') {
        timer = setTimeout(() => void refresh(), 2000);
      }
    }
  }

  return {
    refresh: () => refresh(),
    launched() {
      update('open');
      return refresh();
    },
    disconnect: () => refresh(true),
    cancel,
  };
}
