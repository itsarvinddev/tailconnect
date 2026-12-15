// SPDX-License-Identifier: AGPL-3.0-only

/**
 * TailConnect Ephemeral Browser-to-Browser WebRTC Signaling Worker
 *
 * Implements the exact same `/api/b2b/*` HTTP + WebSocket signaling contract as
 * Go's `internal/signaling/b2b_relay.go`, backed by RAM-only Cloudflare Durable
 * Objects (`SignalRoom`). Media, chat, files, clipboard, and annotations ride
 * 100% end-to-end encrypted P2P over WebRTC directly between browsers.
 */

export interface RoomSocket {
  accept?: () => void;
  send: (data: string) => void;
  close: (code?: number, reason?: string) => void;
  addEventListener: (event: string, listener: (ev: { data?: unknown }) => void) => void;
}

export interface DurableObjectIdLike {
  toString(): string;
}

export interface DurableObjectStubLike {
  fetch(request: Request): Promise<Response>;
}

export interface DurableObjectNamespaceLike {
  idFromName(name: string): DurableObjectIdLike;
  get(id: DurableObjectIdLike): DurableObjectStubLike;
}

export interface Env {
  SIGNAL_ROOMS: DurableObjectNamespaceLike;
}

export interface B2BSignalMsg {
  type: string;
  room_id?: string;
  from?: string;
  to?: string;
  display_name?: string;
  payload?: unknown;
  sent_at?: string;
}

interface GuestEntry {
  peerId: string;
  displayName: string;
  approved: boolean;
  socket: RoomSocket | null;
}

interface RoomState {
  roomId: string;
  title: string;
  hostName: string;
  hostToken: string;
  guestToken: string;
  pin: string;
  createdAt: number;
  expiresAt: number;
  hostSocket: RoomSocket | null;
  guests: Map<string, GuestEntry>;
}

const ROOM_TTL_MS = 4 * 60 * 60 * 1000;
const MAX_GUESTS_PER_ROOM = 8;
const MAX_SIGNAL_BYTES = 64 * 1024;

function corsHeaders(): Record<string, string> {
  return {
    'Access-Control-Allow-Origin': '*',
    'Access-Control-Allow-Methods': 'GET, POST, DELETE, OPTIONS',
    'Access-Control-Allow-Headers': 'Content-Type',
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      'Content-Type': 'application/json; charset=utf-8',
      ...corsHeaders(),
    },
  });
}

function randomBase64URL(byteLen: number): string {
  const bytes = new Uint8Array(byteLen);
  crypto.getRandomValues(bytes);
  let bin = '';
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

function randomPin(): string {
  const arr = new Uint32Array(1);
  crypto.getRandomValues(arr);
  return String(arr[0] % 1_000_000).padStart(6, '0');
}

function timingSafeEqual(a: string, b: string): boolean {
  const enc = new TextEncoder();
  const ab = enc.encode(a);
  const bb = enc.encode(b);
  if (ab.length !== bb.length) return false;
  let diff = 0;
  for (let i = 0; i < ab.length; i++) {
    diff |= ab[i] ^ bb[i];
  }
  return diff === 0;
}

function createWebSocketPair(): [RoomSocket, RoomSocket] {
  const PairCtor = (
    globalThis as unknown as { WebSocketPair?: new () => Record<number, RoomSocket> }
  ).WebSocketPair;
  if (!PairCtor) {
    throw new Error('WebSocketPair is only available in Cloudflare Workers runtime');
  }
  const pair = new PairCtor();
  return [pair[0], pair[1]];
}

export class SignalRoom {
  private room: RoomState | null = null;
  private readonly socketPairFactory: () => [RoomSocket, RoomSocket];

  constructor(
    _state?: unknown,
    _env?: unknown,
    socketPairFactory: () => [RoomSocket, RoomSocket] = createWebSocketPair,
  ) {
    this.socketPairFactory = socketPairFactory;
  }

  private safeSend(sock: RoomSocket | null, msg: B2BSignalMsg): void {
    if (!sock) return;
    try {
      sock.send(JSON.stringify(msg));
    } catch {
      // Ignore closed socket write errors
    }
  }

  private checkExpired(): boolean {
    if (!this.room) return true;
    if (Date.now() > this.room.expiresAt) {
      this.room.hostSocket?.close(1000, 'room expired');
      for (const g of this.room.guests.values()) {
        g.socket?.close(1000, 'room expired');
      }
      this.room = null;
      return true;
    }
    return false;
  }

  async fetch(request: Request): Promise<Response> {
    if (request.method === 'OPTIONS') {
      return new Response(null, { status: 204, headers: corsHeaders() });
    }

    const url = new URL(request.url);
    const parts = url.pathname.split('/').filter(Boolean);
    // Expected: /api/b2b/rooms[/{id}[/join|/ws]]
    const action = parts[parts.length - 1] ?? '';

    if (request.method === 'POST' && action === 'init') {
      const body = (await request.json().catch(() => ({}))) as {
        room_id?: string;
        host_name?: string;
        title?: string;
      };
      const roomId = body.room_id?.trim() || `b2b_${randomBase64URL(8)}`;
      const hostName = body.host_name?.trim() || 'Browser Host';
      const title = body.title?.trim() || `${hostName} · Browser P2P`;
      const now = Date.now();
      this.room = {
        roomId,
        title,
        hostName,
        hostToken: randomBase64URL(18),
        guestToken: randomBase64URL(18),
        pin: randomPin(),
        createdAt: now,
        expiresAt: now + ROOM_TTL_MS,
        hostSocket: null,
        guests: new Map(),
      };
      return jsonResponse(
        {
          room_id: this.room.roomId,
          title: this.room.title,
          host_name: this.room.hostName,
          host_token: this.room.hostToken,
          guest_token: this.room.guestToken,
          pin: this.room.pin,
          expires_at: new Date(this.room.expiresAt).toISOString(),
        },
        201,
      );
    }

    if (this.checkExpired() || !this.room) {
      return jsonResponse({ error: 'browser-to-browser room not found or expired' }, 404);
    }
    const rm = this.room;

    if (request.method === 'POST' && action === 'join') {
      const body = (await request.json().catch(() => null)) as {
        token?: string;
        pin?: string;
        display_name?: string;
      } | null;
      if (!body) {
        return jsonResponse({ error: 'invalid JSON body' }, 400);
      }
      if (!timingSafeEqual((body.token ?? '').trim(), rm.guestToken)) {
        return jsonResponse({ error: 'invalid room invite token' }, 403);
      }
      if (!timingSafeEqual((body.pin ?? '').trim(), rm.pin)) {
        return jsonResponse({ error: 'incorrect 6-digit PIN' }, 403);
      }
      if (rm.guests.size >= MAX_GUESTS_PER_ROOM) {
        return jsonResponse({ error: 'maximum participants reached' }, 429);
      }
      const displayName = body.display_name?.trim() || 'Browser Guest';
      const peerId = `bp_${randomBase64URL(6)}`;
      rm.guests.set(peerId, { peerId, displayName, approved: false, socket: null });

      this.safeSend(rm.hostSocket, {
        type: 'b2b_knock',
        room_id: rm.roomId,
        from: peerId,
        display_name: displayName,
        sent_at: new Date().toISOString(),
      });

      return jsonResponse({
        room_id: rm.roomId,
        title: rm.title,
        host_name: rm.hostName,
        peer_id: peerId,
        display_name: displayName,
        status: 'pending_approval',
      });
    }

    if (request.method === 'GET' && action === 'ws') {
      const role = (url.searchParams.get('role') ?? '').trim();
      const token = (url.searchParams.get('token') ?? '').trim();
      const peerId = (url.searchParams.get('peer_id') ?? '').trim();

      let isHost = false;
      if (role === 'host') {
        if (!timingSafeEqual(token, rm.hostToken)) {
          return jsonResponse({ error: 'invalid host token' }, 403);
        }
        isHost = true;
      } else if (role === 'guest') {
        if (!timingSafeEqual(token, rm.guestToken)) {
          return jsonResponse({ error: 'invalid guest token' }, 403);
        }
        if (!rm.guests.has(peerId)) {
          return jsonResponse({ error: 'unknown peer_id' }, 403);
        }
      } else {
        return jsonResponse({ error: 'role must be host or guest' }, 400);
      }

      const [client, server] = this.socketPairFactory();
      server.accept?.();
      this.attachSocket(server, isHost ? 'b2b_host' : peerId, isHost);

      return new Response(null, {
        status: 101,
        // Workers runtime expects `webSocket` property on the 101 ResponseInit.
        ...({ webSocket: client } as Record<string, unknown>),
      } as ResponseInit);
    }

    return jsonResponse({ error: 'not found' }, 404);
  }

  attachSocket(sock: RoomSocket, peerId: string, isHost: boolean): void {
    const rm = this.room;
    if (!rm) {
      sock.close(1000, 'room closed');
      return;
    }

    if (isHost) {
      rm.hostSocket?.close(1000, 'replaced');
      rm.hostSocket = sock;
      for (const g of rm.guests.values()) {
        if (!g.approved) {
          this.safeSend(sock, {
            type: 'b2b_knock',
            room_id: rm.roomId,
            from: g.peerId,
            display_name: g.displayName,
            sent_at: new Date().toISOString(),
          });
        }
      }
    } else {
      const guest = rm.guests.get(peerId);
      if (!guest) {
        sock.close(1008, 'unknown guest');
        return;
      }
      guest.socket?.close(1000, 'replaced');
      guest.socket = sock;
      if (guest.approved) {
        this.safeSend(sock, {
          type: 'b2b_approved',
          room_id: rm.roomId,
          from: 'b2b_host',
          to: peerId,
          sent_at: new Date().toISOString(),
        });
      } else {
        this.safeSend(rm.hostSocket, {
          type: 'b2b_knock',
          room_id: rm.roomId,
          from: peerId,
          display_name: guest.displayName,
          sent_at: new Date().toISOString(),
        });
      }
    }

    sock.addEventListener('message', (ev) => {
      const raw = typeof ev.data === 'string' ? ev.data : '';
      if (!raw || raw.length > MAX_SIGNAL_BYTES || !this.room) return;
      let msg: B2BSignalMsg;
      try {
        msg = JSON.parse(raw) as B2BSignalMsg;
      } catch {
        return;
      }
      msg.room_id = this.room.roomId;
      msg.from = peerId;
      msg.sent_at = new Date().toISOString();

      if (isHost) {
        const target = msg.to ? this.room.guests.get(msg.to) : undefined;
        if (!target) return;
        if (msg.type === 'b2b_approved') {
          target.approved = true;
        } else if (msg.type === 'b2b_rejected') {
          this.room.guests.delete(target.peerId);
        }
        this.safeSend(target.socket, msg);
      } else {
        const guest = this.room.guests.get(peerId);
        if (guest?.approved && this.room.hostSocket) {
          msg.to = 'b2b_host';
          this.safeSend(this.room.hostSocket, msg);
        }
      }
    });

    sock.addEventListener('close', () => {
      if (!this.room) return;
      if (isHost && this.room.hostSocket === sock) {
        this.room.hostSocket = null;
        for (const g of this.room.guests.values()) {
          this.safeSend(g.socket, {
            type: 'b2b_room_closed',
            room_id: this.room.roomId,
            from: 'b2b_host',
          });
        }
        this.room = null;
      } else if (!isHost) {
        const g = this.room.guests.get(peerId);
        if (g && g.socket === sock) {
          g.socket = null;
          this.safeSend(this.room.hostSocket, {
            type: 'b2b_peer_left',
            room_id: this.room.roomId,
            from: peerId,
          });
        }
      }
    });
  }
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    if (request.method === 'OPTIONS') {
      return new Response(null, { status: 204, headers: corsHeaders() });
    }

    const url = new URL(request.url);
    if (url.pathname === '/health' || url.pathname === '/api/health') {
      return jsonResponse({ status: 'ok', service: 'tailassist-signal-worker' });
    }

    // POST /api/b2b/rooms -> create new room in its dedicated Durable Object.
    if (request.method === 'POST' && url.pathname === '/api/b2b/rooms') {
      const body = (await request.json().catch(() => ({}))) as {
        host_name?: string;
        title?: string;
      };
      const roomId = `b2b_${randomBase64URL(8)}`;
      const stub = env.SIGNAL_ROOMS.get(env.SIGNAL_ROOMS.idFromName(roomId));
      return stub.fetch(
        new Request(`${url.origin}/api/b2b/rooms/${roomId}/init`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ ...body, room_id: roomId }),
        }),
      );
    }

    // /api/b2b/rooms/{id}/join or /api/b2b/rooms/{id}/ws
    const match = url.pathname.match(/^\/api\/b2b\/rooms\/([^/]+)\/(join|ws)$/);
    if (match) {
      const roomId = decodeURIComponent(match[1]);
      const stub = env.SIGNAL_ROOMS.get(env.SIGNAL_ROOMS.idFromName(roomId));
      return stub.fetch(request);
    }

    return jsonResponse({ error: 'not found' }, 404);
  },
};
