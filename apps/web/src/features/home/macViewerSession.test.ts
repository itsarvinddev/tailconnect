import { expect, test } from 'bun:test';
import {
  macViewerFrame,
  macViewerMessage,
  monitorMacViewer,
  type ViewerStatus,
} from './macViewerSession';

test('a new monitor reads local state once and only open viewers are polled', async () => {
  const requests = { open: 0, idle: 0 };
  const updates: ViewerStatus[] = [];
  let resolveEnd!: () => void;
  const closed = new Promise<void>((resolve) => {
    resolveEnd = resolve;
  });
  const local = {
    async getMacViewerSession() {
      return { active: ++requests.open === 1 };
    },
    async disconnectMacViewer() {
      throw new Error('unexpected disconnect');
    },
  };
  const monitor = monitorMacViewer((status) => {
    updates.push(status);
    if (status === 'idle') resolveEnd();
  }, local);
  const idle = monitorMacViewer(() => {}, {
    ...local,
    async getMacViewerSession() {
      requests.idle++;
      return { active: false };
    },
  });
  try {
    await idle.refresh();
    expect(requests.open).toBe(0);
    await monitor.refresh();
    expect(updates).toEqual(['open']);
    await closed;
    expect(requests).toEqual({ open: 2, idle: 1 });
    expect(updates).toEqual(['open', 'idle']);
  } finally {
    monitor.cancel();
    idle.cancel();
  }
});

test('disconnect cancels a stale post-launch read and the old response cannot reopen the viewer', async () => {
  const updates: ViewerStatus[] = [];
  let resolveOld!: (result: { active: boolean }) => void;
  let signal: AbortSignal | undefined;
  const monitor = monitorMacViewer((status) => updates.push(status), {
    getMacViewerSession(controller) {
      signal = controller;
      return new Promise((resolve) => {
        resolveOld = resolve;
      });
    },
    async disconnectMacViewer() {
      return { active: false };
    },
  });
  try {
    const first = monitor.launched();
    expect(signal?.aborted).toBe(false);
    expect(updates).toEqual(['open']);
    await monitor.disconnect();
    expect(signal?.aborted).toBe(true);
    resolveOld({ active: true });
    await first;
    expect(updates).toEqual(['open', 'disconnecting', 'idle']);
  } finally {
    monitor.cancel();
  }
});

test('failed reads and disconnects never report a closed viewer until teardown is confirmed', async () => {
  const updates: ViewerStatus[] = [];
  let attempts = 0;
  const monitor = monitorMacViewer((status) => updates.push(status), {
    async getMacViewerSession() {
      throw new Error('local API unavailable');
    },
    async disconnectMacViewer() {
      if (++attempts === 1) throw new Error('disconnected before response');
      return { active: attempts === 2 };
    },
  });
  try {
    await monitor.launched();
    await monitor.disconnect();
    await monitor.disconnect();
    expect(updates).toEqual([
      'open',
      'checkingFailed',
      'disconnecting',
      'disconnectFailed',
      'disconnecting',
      'disconnectFailed',
    ]);
    await monitor.disconnect();
    expect(updates.at(-1)).toBe('idle');
  } finally {
    monitor.cancel();
  }
});

test('only a fresh ticket and a separate canonical loopback origin can open a session', () => {
  const dashboard = 'http://127.0.0.1:7443';
  const origin = 'http://127.0.0.1:39877';
  const ticket = `${'X'.repeat(41)}-_`;
  const launch = { launched: true, viewer_origin: origin, ticket };
  expect(macViewerFrame(launch, dashboard)).toEqual({ origin, src: `${origin}/#${ticket}` });
  expect(macViewerFrame({ ...launch, launched: false }, dashboard)).toBeNull();
  expect(macViewerFrame(launch, 'http://localhost:39877')).toBeNull();
  for (const viewer_origin of [
    dashboard,
    'http://localhost:39877',
    'http://127.1:39877',
    'http://127.0.0.1.example:39877',
    'http://127.0.0.1@evil:39877',
    'http://user@127.0.0.1:39877',
    'http://127.0.0.1:1023',
    'http://127.0.0.1:65536',
    'http://127.0.0.1:04522',
    'http://100.64.6.9:39877',
    'https://127.0.0.1:39877',
    'javascript:alert(1)',
    `${origin}/`,
    `${origin}?x`,
    `${origin}#`,
    `${origin}\n`,
  ]) {
    expect(macViewerFrame({ ...launch, viewer_origin }, dashboard)).toBeNull();
  }
  for (const invalid of [
    '',
    ticket.slice(1),
    `${ticket}a`,
    `${ticket.slice(1)}/`,
    `${ticket}\n`,
    `#${ticket.slice(1)}`,
  ]) {
    expect(macViewerFrame({ ...launch, ticket: invalid }, dashboard)).toBeNull();
  }
});

test('session messages require the exact frame and origin and a known status string', () => {
  const origin = 'http://127.0.0.1:39877';
  const frame = {} as Window;
  const event = { origin, source: frame, data: 'tailconnect:connected' };
  const read = (overrides: Partial<MessageEvent> = {}) =>
    macViewerMessage({ ...event, ...overrides } as MessageEvent, origin, frame);
  expect(read()).toBe('connected');
  expect(read({ data: 'tailconnect:failed' })).toBe('failed');
  expect(read({ origin: 'http://127.0.0.1:39878' })).toBeUndefined();
  expect(read({ source: {} as Window })).toBeUndefined();
  expect(read({ data: 'tailconnect:disconnect' })).toBeUndefined();
  expect(read({ data: { status: 'tailconnect:connected' } })).toBeUndefined();
  expect(
    macViewerMessage({ ...event, source: null } as MessageEvent, origin, null),
  ).toBeUndefined();
});
