import { afterEach, beforeEach, describe, expect, test } from 'bun:test';
import { participantSession, rememberParticipantSession } from './participantSession';
import { RECONNECT_WINDOW_MS, SignalingSocket, type SignalingSocketState } from './ws';

type CloseHandler = (event: { code: number }) => void;

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  static readonly OPEN = 1;

  readonly url: string;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: CloseHandler | null = null;
  onerror: (() => void) | null = null;
  sent: string[] = [];
  closed = false;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  send(payload: string): void {
    this.sent.push(payload);
  }

  close(): void {
    this.closed = true;
  }

  open(): void {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }

  serverClose(code: number): void {
    this.readyState = 3;
    this.onclose?.({ code });
  }
}

const originalWebSocket = globalThis.WebSocket;
const originalWindow = (globalThis as { window?: unknown }).window;
const originalDocument = (globalThis as { document?: unknown }).document;

let visibility: 'visible' | 'hidden' = 'visible';
let visibilityListeners: Array<() => void> = [];
let onlineListeners: Array<() => void> = [];

function installGlobals(): void {
  FakeWebSocket.instances = [];
  visibility = 'visible';
  visibilityListeners = [];
  onlineListeners = [];

  (globalThis as { WebSocket: unknown }).WebSocket = FakeWebSocket;
  const fakeWindow = {
    location: { protocol: 'https:', host: 'host.tailnet.ts.net' },
    setTimeout: (fn: () => void, ms: number) => setTimeout(fn, ms),
    clearTimeout: (id: ReturnType<typeof setTimeout>) => clearTimeout(id),
    addEventListener: (type: string, fn: () => void) => {
      if (type === 'online') onlineListeners.push(fn);
    },
    removeEventListener: (type: string, fn: () => void) => {
      if (type === 'online') onlineListeners = onlineListeners.filter((f) => f !== fn);
    },
  };
  (globalThis as { window: unknown }).window = fakeWindow;
  (globalThis as { document: unknown }).document = {
    get visibilityState() {
      return visibility;
    },
    addEventListener: (type: string, fn: () => void) => {
      if (type === 'visibilitychange') visibilityListeners.push(fn);
    },
    removeEventListener: (type: string, fn: () => void) => {
      if (type === 'visibilitychange')
        visibilityListeners = visibilityListeners.filter((f) => f !== fn);
    },
  };
}

function restoreGlobals(): void {
  (globalThis as { WebSocket: unknown }).WebSocket = originalWebSocket;
  (globalThis as { window?: unknown }).window = originalWindow;
  (globalThis as { document?: unknown }).document = originalDocument;
}

function makeSocket(states: SignalingSocketState[]) {
  return new SignalingSocket({
    roomId: 'rm_test',
    participantId: 'p_test',
    token: 'tok',
    onMessage: () => {},
    onStateChange: (s) => states.push(s),
  });
}

const tick = (ms = 0) => new Promise((resolve) => setTimeout(resolve, ms));

describe('SignalingSocket reconnect policy', () => {
  beforeEach(installGlobals);
  afterEach(restoreGlobals);

  test('does not reconnect after a terminal close code and clears participant session', () => {
    for (const code of [1001, 1008]) {
      FakeWebSocket.instances = [];
      rememberParticipantSession({
        room_id: 'rm_test',
        participant: { id: 'p_test' },
        session_token: `secret-${code}`,
      });
      const states: SignalingSocketState[] = [];
      const socket = makeSocket(states);
      socket.connect();

      const ws = FakeWebSocket.instances[0];
      ws.open();
      ws.serverClose(code);

      expect(states.at(-1)).toBe('closed');
      expect(FakeWebSocket.instances).toHaveLength(1);
      expect(participantSession('rm_test', 'p_test')).toBe('');
    }
  });

  test('reconnects after a transient close and reports the episode budget', async () => {
    const states: SignalingSocketState[] = [];
    const socket = makeSocket(states);
    socket.connect();

    const first = FakeWebSocket.instances[0];
    expect(socket.reconnectBudgetRemainingMs()).toBeNull();
    first.open();
    first.serverClose(1006);

    expect(states.at(-1)).toBe('reconnecting');
    expect(socket.reconnectBudgetRemainingMs()).toBeGreaterThan(0);
    expect(socket.reconnectBudgetRemainingMs()).toBeLessThanOrEqual(RECONNECT_WINDOW_MS);

    await tick(700);
    expect(FakeWebSocket.instances.length).toBeGreaterThan(1);
    socket.close();
  });

  test('a successful handshake resets the reconnect episode', async () => {
    const states: SignalingSocketState[] = [];
    const socket = makeSocket(states);
    socket.connect();

    FakeWebSocket.instances[0].serverClose(1006);
    expect(socket.reconnectBudgetRemainingMs()).not.toBeNull();

    await tick(700);
    const second = FakeWebSocket.instances.at(-1);
    expect(second).toBeDefined();
    second?.open();

    expect(socket.reconnectBudgetRemainingMs()).toBeNull();
    socket.close();
  });

  test('parks while the tab is hidden and resumes when it becomes visible', async () => {
    const states: SignalingSocketState[] = [];
    const socket = makeSocket(states);
    socket.connect();

    visibility = 'hidden';
    FakeWebSocket.instances[0].serverClose(1006);

    await tick(700);
    expect(FakeWebSocket.instances).toHaveLength(1);

    visibility = 'visible';
    for (const fn of visibilityListeners) fn();
    expect(FakeWebSocket.instances.length).toBeGreaterThan(1);
    socket.close();
  });

  test('resumes a parked reconnect when the browser regains connectivity', async () => {
    const states: SignalingSocketState[] = [];
    const socket = makeSocket(states);
    socket.connect();

    visibility = 'hidden';
    FakeWebSocket.instances[0].serverClose(1006);
    await tick(700);
    expect(FakeWebSocket.instances).toHaveLength(1);

    for (const fn of onlineListeners) fn();
    expect(FakeWebSocket.instances.length).toBeGreaterThan(1);
    socket.close();
  });

  test('close() detaches its window and document listeners', () => {
    const states: SignalingSocketState[] = [];
    const socket = makeSocket(states);
    socket.connect();
    expect(visibilityListeners).toHaveLength(1);
    expect(onlineListeners).toHaveLength(1);

    socket.close();
    expect(visibilityListeners).toHaveLength(0);
    expect(onlineListeners).toHaveLength(0);
    expect(states.at(-1)).toBe('closed');
  });

  test('abandons a stalled handshake and ignores late messages from the old connection', () => {
    const timers: Array<() => void> = [];
    window.setTimeout = ((fn: () => void) => timers.push(fn)) as typeof window.setTimeout;
    window.clearTimeout = () => {};
    const states: SignalingSocketState[] = [];
    let messages = 0;
    const socket = new SignalingSocket({
      roomId: 'room',
      participantId: 'viewer',
      token: 'token',
      onMessage: () => {
        messages++;
      },
      onStateChange: (state) => states.push(state),
    });
    socket.connect();
    const first = FakeWebSocket.instances[0];
    timers[0]();
    expect(first.closed).toBe(true);
    expect(states.at(-1)).toBe('reconnecting');
    timers[1]();
    const second = FakeWebSocket.instances[1];
    second.open();
    first.onmessage?.({ data: '{}' });
    expect(messages).toBe(0);
    second.onmessage?.({ data: '{}' });
    expect(messages).toBe(1);
    socket.close();
  });

  test('exposes a two-minute reconnect window', () => {
    expect(RECONNECT_WINDOW_MS).toBe(120_000);
  });
});
