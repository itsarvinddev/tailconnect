import type { SignalEnvelope } from '@tailassist/protocol';
import { api } from './api';

export type SignalingSocketState = 'connecting' | 'connected' | 'reconnecting' | 'closed';

export interface SignalingSocketOptions {
  roomId: string;
  participantId: string;
  token: string;
  onMessage: (env: SignalEnvelope) => void;
  onStateChange?: (state: SignalingSocketState) => void;
}

const INITIAL_BACKOFF_MS = 500;
const MAX_BACKOFF_MS = 8000;

/**
 * Auto-reconnecting browser WebSocket client for /api/rooms/{id}/ws.
 * Stops reconnecting cleanly when the host revokes the participant (1008)
 * or closes the room (1001).
 */
export class SignalingSocket {
  private readonly opts: SignalingSocketOptions;
  private ws: WebSocket | null = null;
  private reconnectTimer: number | null = null;
  private backoffMs = INITIAL_BACKOFF_MS;
  private disposed = false;

  constructor(opts: SignalingSocketOptions) {
    this.opts = opts;
  }

  connect(): void {
    if (this.disposed) return;
    this.clearTimer();
    this.opts.onStateChange?.(this.ws ? 'reconnecting' : 'connecting');

    const url = api.roomWebSocketURL(this.opts.roomId, this.opts.participantId, this.opts.token);
    const socket = new WebSocket(url);
    this.ws = socket;

    socket.onopen = () => {
      if (this.disposed || this.ws !== socket) {
        socket.close();
        return;
      }
      this.backoffMs = INITIAL_BACKOFF_MS;
      this.opts.onStateChange?.('connected');
    };

    socket.onmessage = (event) => {
      if (this.disposed || typeof event.data !== 'string') return;
      try {
        const env = JSON.parse(event.data) as SignalEnvelope;
        this.opts.onMessage(env);
      } catch {
        // Ignore malformed frames
      }
    };

    socket.onclose = (event) => {
      if (this.disposed || this.ws !== socket) return;
      this.ws = null;
      // 1001 (room closed) or 1008 (revoked) are terminal — do not reconnect.
      if (event.code === 1001 || event.code === 1008) {
        this.disposed = true;
        this.opts.onStateChange?.('closed');
        return;
      }
      this.scheduleReconnect();
    };

    socket.onerror = () => {
      // onclose will trigger backoff reconnect
    };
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
    if (this.ws) {
      this.ws.close(1000, 'client closed');
      this.ws = null;
    }
    this.opts.onStateChange?.('closed');
  }

  private scheduleReconnect(): void {
    if (this.disposed) return;
    this.opts.onStateChange?.('reconnecting');
    const delay = this.backoffMs;
    this.backoffMs = Math.min(this.backoffMs * 2, MAX_BACKOFF_MS);
    this.reconnectTimer = window.setTimeout(() => {
      this.connect();
    }, delay);
  }

  private clearTimer(): void {
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }
}
