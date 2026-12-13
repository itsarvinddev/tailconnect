import { api, type MacViewerLaunch } from '../../lib/api';

// Never mount the sandbox on the dashboard's own origin. The frame receives
// the one-use ticket in the fragment only, outside the HTTP request.
export function macViewerFrame(result: MacViewerLaunch, dashboardOrigin: string) {
  if (result?.launched !== true) return null;
  const { viewer_origin: origin, ticket } = result;
  if (typeof origin !== 'string' || typeof ticket !== 'string') return null;
  const port = /^http:\/\/127\.0\.0\.1:([1-9]\d{3,4})$/.exec(origin)?.[1];
  if (!port || Number(port) < 1024 || Number(port) > 65535) return null;
  if (new URL(dashboardOrigin).port === port || !/^[A-Za-z0-9_-]{43}$/.test(ticket)) return null;
  return { origin, src: `${origin}/#${ticket}` };
}

export function macViewerMessage(event: MessageEvent, origin: string, frame: Window | null) {
  if (!frame || event.source !== frame || event.origin !== origin) return;
  if (event.data === 'tailassist:connected') return 'connected';
  if (event.data === 'tailassist:failed') return 'failed';
}

export type ViewerStatus =
  | 'idle'
  | 'open'
  | 'checkingFailed'
  | 'disconnecting'
  | 'disconnectFailed';

// One request at a time. A late status response must never resurrect a
// disconnected session. Only an explicit user action requests disconnection.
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
