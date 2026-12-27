import type { SignalEnvelope } from '@tailconnect/protocol';
import { api } from './api';
import { clearParticipantSession, clearRoomParticipantSessions } from './participantSession';

export type SignalingSocketState = 'connecting' | 'connected' | 'reconnecting' | 'closed';

export interface SignalingSocketOptions {
  roomId: string;
  participantId: string;
  token: string;
  onMessage: (env: SignalEnvelope) => void;
  onStateChange?: (state: SignalingSocketState) => void;
}

const HANDSHAKE_TIMEOUT_MS = 15_000;
const INITIAL_BACKOFF_MS = 500;
const MAX_BACKOFF_MS = 5000;
const WS_CLOSE_GOING_AWAY = 1001;
const WS_CLOSE_POLICY_VIOLATION = 1008;

export const RECONNECT_WINDOW_MS = 120_000;

export class SignalingSocket {
  private readonly opts: SignalingSocketOptions;
  private ws: WebSocket | null = null;
  private reconnectTimer: number | null = null;
  private backoffMs = INITIAL_BACKOFF_MS;
  private disposed = false;
  private episodeStartedAt: number | null = null;
  private parked = false;
  private listenersAttached = false;

  constructor(opts: SignalingSocketOptions) {
    this.opts = opts;
  }

  connect(): void {
    if (this.disposed) return;
    this.clearTimer();
    this.attachListeners();
    this.opts.onStateChange?.(this.ws ? 'reconnecting' : 'connecting');

    const url = api.roomWebSocketURL(this.opts.roomId, this.opts.participantId, this.opts.token);
    const socket = new WebSocket(url);
    this.ws = socket;
    this.reconnectTimer = window.setTimeout(() => {
      if (this.disposed || this.ws !== socket) return;
      this.reconnectTimer = null;
      this.ws = null;
      socket.close();
      this.scheduleReconnect();
    }, HANDSHAKE_TIMEOUT_MS);

    socket.onopen = () => {
      if (this.disposed || this.ws !== socket) {
        socket.close();
        return;
      }
      this.clearTimer();
      this.backoffMs = INITIAL_BACKOFF_MS;
      this.episodeStartedAt = null;
      this.parked = false;
      this.opts.onStateChange?.('connected');
    };

    socket.onmessage = (event) => {
      if (this.disposed || this.ws !== socket || typeof event.data !== 'string') return;
      try {
        const env = JSON.parse(event.data) as SignalEnvelope;
        this.opts.onMessage(env);
      } catch {}
    };

    socket.onclose = (event) => {
      if (this.disposed || this.ws !== socket) return;
      this.clearTimer();
      this.ws = null;
      if (event.code === WS_CLOSE_GOING_AWAY || event.code === WS_CLOSE_POLICY_VIOLATION) {
        this.disposed = true;
        this.detachListeners();
        if (event.code === WS_CLOSE_GOING_AWAY) {
          clearRoomParticipantSessions(this.opts.roomId);
        } else {
          clearParticipantSession(this.opts.roomId, this.opts.participantId);
        }
        this.opts.onStateChange?.('closed');
        return;
      }
      this.scheduleReconnect();
    };

    socket.onerror = () => {};
  }

  send(env: SignalEnvelope): boolean {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      return false;
    }
    this.ws.send(JSON.stringify(env));
    return true;
  }

  close(): void {
    this.disposed = true;
    this.clearTimer();
    this.detachListeners();
    if (this.ws) {
      this.ws.close(1000, 'client closed');
      this.ws = null;
    }
    this.opts.onStateChange?.('closed');
  }

  reconnectBudgetRemainingMs(): number | null {
    if (this.episodeStartedAt === null) return null;
    return Math.max(0, RECONNECT_WINDOW_MS - (Date.now() - this.episodeStartedAt));
  }

  private scheduleReconnect(): void {
    if (this.disposed) return;
    this.opts.onStateChange?.('reconnecting');

    const now = Date.now();
    if (this.episodeStartedAt === null) {
      this.episodeStartedAt = now;
    }
    if (now - this.episodeStartedAt >= RECONNECT_WINDOW_MS) {
      this.disposed = true;
      this.detachListeners();
      this.opts.onStateChange?.('closed');
      return;
    }

    if (this.isHidden()) {
      this.parked = true;
      return;
    }

    const delay = this.backoffMs;
    this.backoffMs = Math.min(this.backoffMs * 2, MAX_BACKOFF_MS);
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }

  private isHidden(): boolean {
    return typeof document !== 'undefined' && document.visibilityState === 'hidden';
  }

  private readonly resume = (): void => {
    if (!this.parked || this.disposed) return;
    this.parked = false;
    this.connect();
  };

  private attachListeners(): void {
    if (this.listenersAttached || typeof document === 'undefined') return;
    this.listenersAttached = true;
    document.addEventListener('visibilitychange', this.resume);
    window.addEventListener('online', this.resume);
  }

  private detachListeners(): void {
    if (!this.listenersAttached) return;
    this.listenersAttached = false;
    document.removeEventListener('visibilitychange', this.resume);
    window.removeEventListener('online', this.resume);
  }

  private clearTimer(): void {
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }
}
