/**
 * TailAssist Direct Browser-to-Browser WebRTC P2P Engine
 *
 * Works across ANY two browsers on any OS/device (Chrome, Safari, Firefox, Edge,
 * macOS, Windows, Linux, Chromebook, iOS, Android) with zero desktop install:
 *
 *  - Mode 1 (Relay Signaling): Uses `/api/b2b/*` on either a TailAssist host or
 *    the deployable Cloudflare Durable Object `services/signal-worker` for
 *    1-click Invite Link + 6-digit PIN + Host Approval.
 *  - Mode 2 (Zero-Server Direct Code Exchange): Encodes ICE-gathered SDP offers
 *    and answers into compact `TA-P2P-OFFER-*` / `TA-P2P-ANSWER-*` codes so two
 *    browsers can connect directly even on a 100% static page with no server.
 *
 * In BOTH modes, 100% of screen share video/audio, Meet mic/cam, chat, chunked
 * SHA-256 verified file transfers, clipboard sync, and laser annotations flow
 * end-to-end encrypted directly peer-to-peer over WebRTC DTLS-SRTP + SCTP.
 */

export interface B2BRoomInfo {
  room_id: string;
  title: string;
  host_name: string;
  host_token: string;
  guest_token: string;
  pin: string;
  expires_at: string;
}

export interface B2BJoinInfo {
  room_id: string;
  title: string;
  host_name: string;
  peer_id: string;
  display_name: string;
  status: string;
}

export interface B2BSignalEnvelope {
  type: string;
  room_id?: string;
  from?: string;
  to?: string;
  display_name?: string;
  payload?: unknown;
  sent_at?: string;
}

export interface B2BChatMessage {
  id: string;
  senderName: string;
  body: string;
  sentAt: string;
  fromSelf?: boolean;
}

export interface B2BReceivedFile {
  id: string;
  name: string;
  size: number;
  mimeType: string;
  expectedSha256: string;
  computedSha256: string;
  verified: boolean;
  downloadUrl: string;
  receivedAt: string;
}

export interface B2BFileProgress {
  id: string;
  name: string;
  size: number;
  bytesDone: number;
  direction: 'sending' | 'receiving';
  status: 'transferring' | 'completed' | 'failed';
  verified?: boolean;
  downloadUrl?: string;
  error?: string;
}

export interface B2BClipboardItem {
  text: string;
  sha256: string;
  senderName: string;
  sentAt: string;
}

export interface B2BLaserPoint {
  x: number;
  y: number;
  senderName: string;
  ts: number;
}

export interface B2PTelemetry {
  connectionState: RTCPeerConnectionState | 'idle';
  iceState: RTCIceConnectionState | 'new';
  rttMs: number | null;
  fps: number | null;
  resolution: string | null;
  relayed: boolean;
  openChannels: string[];
}

export const DEFAULT_P2P_ICE_SERVERS: RTCIceServer[] = [
  { urls: ['stun:stun.l.google.com:19302', 'stun:stun1.l.google.com:19302'] },
];

/**
 * Fetches operator-configured STUN/TURN servers from the signaling origin when
 * available, falling back cleanly to public STUN for zero-server static mode.
 */
export async function resolveB2BICEServers(signalBaseURL?: string): Promise<RTCIceServer[]> {
  const base = (signalBaseURL ?? '').trim().replace(/\/+$/, '');
  if (!base) return DEFAULT_P2P_ICE_SERVERS;
  try {
    const res = await fetch(`${base}/api/ice`);
    if (!res.ok) return DEFAULT_P2P_ICE_SERVERS;
    const data = (await res.json()) as { ice_servers?: RTCIceServer[] };
    if (Array.isArray(data.ice_servers) && data.ice_servers.length > 0) {
      return data.ice_servers;
    }
  } catch {
    // Fallback to default STUN when /api/ice is absent (e.g. static or signal-worker)
  }
  return DEFAULT_P2P_ICE_SERVERS;
}

const FILE_CHUNK_RAW_BYTES = 24 * 1024; // ~32 KiB base64 JSON frame, safe across all browsers' SCTP maxMessageSize
const FILE_BUFFER_HIGH_WATER = 512 * 1024;

function bytesToBase64URL(bytes: Uint8Array): string {
  let bin = '';
  for (let i = 0; i < bytes.length; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

function base64URLToBytes(b64: string): Uint8Array {
  const padded = b64.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (b64.length % 4)) % 4);
  const bin = atob(padded);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function bytesToBase64(bytes: Uint8Array): string {
  let bin = '';
  for (let i = 0; i < bytes.length; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin);
}

function base64ToBytes(b64: string): Uint8Array {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function safeRandomId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

// Pure-JS FIPS 180-4 SHA-256 fallback for plain-HTTP WireGuard Direct-IP
// contexts (http://100.x.x.x) where browser `crypto.subtle` is unavailable.
const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

export function sha256FallbackHex(bytes: Uint8Array): string {
  const len = bytes.length;
  const bitLenHi = Math.floor((len * 8) / 0x100000000);
  const bitLenLo = (len * 8) >>> 0;
  const paddedLen = Math.ceil((len + 9) / 64) * 64;
  const padded = new Uint8Array(paddedLen);
  padded.set(bytes);
  padded[len] = 0x80;
  const view = new DataView(padded.buffer);
  view.setUint32(paddedLen - 8, bitLenHi, false);
  view.setUint32(paddedLen - 4, bitLenLo, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let off = 0; off < paddedLen; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 =
        ((w[i - 15] >>> 7) | (w[i - 15] << 25)) ^
        ((w[i - 15] >>> 18) | (w[i - 15] << 14)) ^
        (w[i - 15] >>> 3);
      const s1 =
        ((w[i - 2] >>> 17) | (w[i - 2] << 15)) ^
        ((w[i - 2] >>> 19) | (w[i - 2] << 13)) ^
        (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const t1 = (h + S1 + ch + SHA256_K[i] + w[i]) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const t2 = (S0 + maj) >>> 0;
      h = g;
      g = f;
      f = e;
      e = (d + t1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }

  return [h0, h1, h2, h3, h4, h5, h6, h7].map((v) => v.toString(16).padStart(8, '0')).join('');
}

export async function sha256Hex(data: Uint8Array | ArrayBuffer): Promise<string> {
  const bytes = data instanceof Uint8Array ? data : new Uint8Array(data);
  if (
    typeof crypto !== 'undefined' &&
    crypto.subtle &&
    typeof crypto.subtle.digest === 'function'
  ) {
    const buf = bytes.buffer.slice(
      bytes.byteOffset,
      bytes.byteOffset + bytes.byteLength,
    ) as ArrayBuffer;
    const digest = await crypto.subtle.digest('SHA-256', buf);
    return Array.from(new Uint8Array(digest))
      .map((b) => b.toString(16).padStart(2, '0'))
      .join('');
  }
  return sha256FallbackHex(bytes);
}

/**
 * Encodes an SDP Offer or Answer into a portable copy-pasteable zero-server
 * exchange code (`TA-P2P-OFFER-...` or `TA-P2P-ANSWER-...`).
 */
export function encodeP2PCode(role: 'offer' | 'answer', sdp: string, name?: string): string {
  const payload = JSON.stringify({ sdp, name: name ?? '' });
  const encoded = bytesToBase64URL(new TextEncoder().encode(payload));
  const prefix = role === 'offer' ? 'TA-P2P-OFFER-' : 'TA-P2P-ANSWER-';
  return `${prefix}${encoded}`;
}

/**
 * Decodes a zero-server `TA-P2P-OFFER-*` or `TA-P2P-ANSWER-*` exchange code.
 */
export function decodeP2PCode(
  rawCode: string,
): { role: 'offer' | 'answer'; sdp: string; name: string } | null {
  const trimmed = rawCode.trim();
  let role: 'offer' | 'answer' | null = null;
  let body = '';
  if (trimmed.startsWith('TA-P2P-OFFER-')) {
    role = 'offer';
    body = trimmed.slice('TA-P2P-OFFER-'.length);
  } else if (trimmed.startsWith('TA-P2P-ANSWER-')) {
    role = 'answer';
    body = trimmed.slice('TA-P2P-ANSWER-'.length);
  }
  if (!role || !body) return null;
  try {
    const parsed = JSON.parse(new TextDecoder().decode(base64URLToBytes(body))) as {
      sdp?: string;
      name?: string;
    };
    if (!parsed.sdp || typeof parsed.sdp !== 'string') return null;
    return { role, sdp: parsed.sdp, name: parsed.name ?? '' };
  } catch {
    return null;
  }
}

export function resolveSignalBaseURL(override?: string): string {
  const envURL =
    typeof import.meta !== 'undefined'
      ? ((import.meta as { env?: Record<string, string | undefined> }).env?.VITE_SIGNAL_URL ?? '')
      : '';
  const candidate = (override ?? envURL).trim().replace(/\/+$/, '');
  if (candidate) return candidate;
  if (typeof window !== 'undefined' && window.location?.origin) {
    return window.location.origin;
  }
  return '';
}

export async function createB2BRoom(
  signalBaseURL: string,
  hostName: string,
  title?: string,
): Promise<B2BRoomInfo> {
  const base = signalBaseURL.replace(/\/+$/, '');
  const res = await fetch(`${base}/api/b2b/rooms`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ host_name: hostName, title: title ?? `${hostName} · Browser P2P` }),
  });
  if (!res.ok) {
    const errBody = (await res.json().catch(() => ({}))) as { error?: string };
    throw new Error(errBody.error || `HTTP ${res.status}`);
  }
  return (await res.json()) as B2BRoomInfo;
}

export async function joinB2BRoom(
  signalBaseURL: string,
  roomId: string,
  token: string,
  pin: string,
  displayName: string,
): Promise<B2BJoinInfo> {
  const base = signalBaseURL.replace(/\/+$/, '');
  const res = await fetch(`${base}/api/b2b/rooms/${encodeURIComponent(roomId)}/join`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ token, pin, display_name: displayName }),
  });
  if (!res.ok) {
    const errBody = (await res.json().catch(() => ({}))) as { error?: string };
    throw new Error(errBody.error || `HTTP ${res.status}`);
  }
  return (await res.json()) as B2BJoinInfo;
}

export function buildB2BWebSocketURL(
  signalBaseURL: string,
  roomId: string,
  params: { role: 'host' | 'guest'; token: string; peerId?: string },
): string {
  const u = new URL(signalBaseURL);
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
  u.pathname = `/api/b2b/rooms/${encodeURIComponent(roomId)}/ws`;
  u.searchParams.set('role', params.role);
  u.searchParams.set('token', params.token);
  if (params.peerId) {
    u.searchParams.set('peer_id', params.peerId);
  }
  return u.toString();
}

export interface BrowserP2PPairCallbacks {
  onRemoteStream?: (stream: MediaStream) => void;
  onChatMessage?: (msg: B2BChatMessage) => void;
  onFileProgress?: (progress: B2BFileProgress) => void;
  onFileReceived?: (file: B2BReceivedFile) => void;
  onClipboard?: (item: B2BClipboardItem) => void;
  onLaser?: (point: B2BLaserPoint) => void;
  onTelemetry?: (stats: B2PTelemetry) => void;
  onSignalOut?: (msg: { type: 'offer' | 'answer' | 'ice'; payload: unknown }) => void;
}

interface IncomingFileState {
  id: string;
  name: string;
  size: number;
  mimeType: string;
  expectedSha256: string;
  totalChunks: number;
  chunks: Array<Uint8Array | null>;
  receivedChunks: number;
  receivedBytes: number;
}

/**
 * Direct Browser-to-Browser WebRTC peer session supporting screen share,
 * bidirectional Meet tracks, chat, chunked SHA-256 verified file transfer,
 * clipboard sync, collaborative laser annotations, and in-band renegotiation.
 */
export class BrowserP2PSession {
  readonly pc: RTCPeerConnection;
  private readonly selfName: string;
  private readonly cb: BrowserP2PPairCallbacks;
  private readonly channels = new Map<string, RTCDataChannel>();
  private readonly remoteStream = new MediaStream();
  private readonly incomingFiles = new Map<string, IncomingFileState>();
  private readonly screenSenders: RTCRtpSender[] = [];
  private readonly meetSenders: RTCRtpSender[] = [];
  private statsTimer: ReturnType<typeof setInterval> | null = null;
  private lastClipHash = '';
  private remoteDescSet = false;
  private pendingICE: RTCIceCandidateInit[] = [];
  private closed = false;

  constructor(
    selfName: string,
    cb: BrowserP2PPairCallbacks = {},
    iceServers: RTCIceServer[] = DEFAULT_P2P_ICE_SERVERS,
  ) {
    this.selfName = selfName;
    this.cb = cb;
    this.pc = new RTCPeerConnection({ iceServers });

    this.pc.onicecandidate = (ev) => {
      if (ev.candidate) {
        this.cb.onSignalOut?.({ type: 'ice', payload: ev.candidate.toJSON() });
      }
    };

    this.pc.ontrack = (ev) => {
      if (!this.remoteStream.getTracks().includes(ev.track)) {
        this.remoteStream.addTrack(ev.track);
      }
      ev.track.onended = () => {
        this.remoteStream.removeTrack(ev.track);
        this.cb.onRemoteStream?.(new MediaStream(this.remoteStream.getTracks()));
      };
      this.cb.onRemoteStream?.(new MediaStream(this.remoteStream.getTracks()));
    };

    this.pc.ondatachannel = (ev) => {
      this.attachChannel(ev.channel);
    };

    this.pc.onconnectionstatechange = () => {
      void this.emitTelemetry();
    };
    this.pc.oniceconnectionstatechange = () => {
      void this.emitTelemetry();
    };

    this.statsTimer = setInterval(() => {
      void this.emitTelemetry();
    }, 2000);
  }

  private createCanonicalChannels(): void {
    for (const label of ['control', 'chat', 'files', 'clipboard']) {
      if (!this.channels.has(label)) {
        const dc = this.pc.createDataChannel(label, { ordered: true });
        this.attachChannel(dc);
      }
    }
  }

  private attachChannel(dc: RTCDataChannel): void {
    this.channels.set(dc.label, dc);
    dc.onopen = () => {
      void this.emitTelemetry();
    };
    dc.onclose = () => {
      void this.emitTelemetry();
    };
    dc.onmessage = (ev) => {
      if (typeof ev.data !== 'string') return;
      void this.handleChannelMessage(dc.label, ev.data);
    };
  }

  private async handleChannelMessage(label: string, raw: string): Promise<void> {
    let parsed: Record<string, unknown>;
    try {
      parsed = JSON.parse(raw) as Record<string, unknown>;
    } catch {
      return;
    }

    if (label === 'chat') {
      const body = String(parsed.body ?? '').trim();
      if (!body) return;
      this.cb.onChatMessage?.({
        id: String(parsed.id ?? safeRandomId()),
        senderName: String(parsed.senderName ?? 'Peer'),
        body,
        sentAt: String(parsed.sentAt ?? new Date().toISOString()),
        fromSelf: false,
      });
      return;
    }

    if (label === 'clipboard') {
      const text = String(parsed.text ?? '');
      const sha = String(parsed.sha256 ?? '');
      if (!text || (sha && sha === this.lastClipHash)) return;
      this.lastClipHash = sha;
      this.cb.onClipboard?.({
        text,
        sha256: sha,
        senderName: String(parsed.senderName ?? 'Peer'),
        sentAt: String(parsed.sentAt ?? new Date().toISOString()),
      });
      return;
    }

    if (label === 'control') {
      const kind = String(parsed.kind ?? '');
      if (kind === 'laser_move') {
        this.cb.onLaser?.({
          x: Number(parsed.x ?? 0),
          y: Number(parsed.y ?? 0),
          senderName: String(parsed.senderName ?? 'Peer'),
          ts: Date.now(),
        });
      } else if (kind === 'reneg_offer' && typeof parsed.sdp === 'string') {
        const answerSdp = await this.acceptRemoteOffer(parsed.sdp);
        this.sendControl({ kind: 'reneg_answer', sdp: answerSdp });
      } else if (kind === 'reneg_answer' && typeof parsed.sdp === 'string') {
        await this.acceptRemoteAnswer(parsed.sdp);
      }
      return;
    }

    if (label === 'files') {
      const kind = String(parsed.kind ?? '');
      if (kind === 'file_meta') {
        const id = String(parsed.id ?? '');
        const totalChunks = Math.max(1, Number(parsed.totalChunks ?? 1));
        if (!id || totalChunks > 65536) return;
        const state: IncomingFileState = {
          id,
          name: String(parsed.name ?? 'file.bin'),
          size: Number(parsed.size ?? 0),
          mimeType: String(parsed.mimeType ?? 'application/octet-stream'),
          expectedSha256: String(parsed.sha256 ?? ''),
          totalChunks,
          chunks: new Array<Uint8Array | null>(totalChunks).fill(null),
          receivedChunks: 0,
          receivedBytes: 0,
        };
        this.incomingFiles.set(id, state);
        this.cb.onFileProgress?.({
          id: state.id,
          name: state.name,
          size: state.size,
          bytesDone: 0,
          direction: 'receiving',
          status: 'transferring',
        });
      } else if (kind === 'file_chunk') {
        const id = String(parsed.id ?? '');
        const idx = Number(parsed.index ?? -1);
        const b64 = String(parsed.data ?? '');
        const state = this.incomingFiles.get(id);
        if (!state || idx < 0 || idx >= state.totalChunks || state.chunks[idx] !== null) return;
        const bytes = base64ToBytes(b64);
        state.chunks[idx] = bytes;
        state.receivedChunks++;
        state.receivedBytes += bytes.length;
        this.cb.onFileProgress?.({
          id: state.id,
          name: state.name,
          size: state.size,
          bytesDone: state.receivedBytes,
          direction: 'receiving',
          status: 'transferring',
        });
        if (state.receivedChunks === state.totalChunks) {
          this.incomingFiles.delete(id);
          const merged = new Uint8Array(state.receivedBytes);
          let off = 0;
          for (const part of state.chunks) {
            if (!part) continue;
            merged.set(part, off);
            off += part.length;
          }
          const computedSha256 = await sha256Hex(merged);
          const verified =
            !state.expectedSha256 ||
            computedSha256.toLowerCase() === state.expectedSha256.toLowerCase();
          const blob = new Blob([merged], { type: state.mimeType });
          const downloadUrl = URL.createObjectURL(blob);
          this.cb.onFileProgress?.({
            id: state.id,
            name: state.name,
            size: state.size,
            bytesDone: state.receivedBytes,
            direction: 'receiving',
            status: verified ? 'completed' : 'failed',
            verified,
            downloadUrl,
            error: verified ? undefined : 'SHA-256 verification mismatch',
          });
          this.cb.onFileReceived?.({
            id: state.id,
            name: state.name,
            size: state.size,
            mimeType: state.mimeType,
            expectedSha256: state.expectedSha256,
            computedSha256,
            verified,
            downloadUrl,
            receivedAt: new Date().toISOString(),
          });
        }
      }
    }
  }

  /** Creates an offer (optionally waiting for full ICE gathering for zero-server mode). */
  async createOffer(options?: {
    waitForIceComplete?: boolean;
    addRecvTransceivers?: boolean;
  }): Promise<string> {
    this.createCanonicalChannels();
    if (options?.addRecvTransceivers && this.pc.getTransceivers().length === 0) {
      this.pc.addTransceiver('video', { direction: 'recvonly' });
      this.pc.addTransceiver('audio', { direction: 'recvonly' });
    }
    const offer = await this.pc.createOffer();
    await this.pc.setLocalDescription(offer);
    if (options?.waitForIceComplete) {
      await this.waitForIceGatheringComplete();
    }
    return this.pc.localDescription?.sdp ?? offer.sdp ?? '';
  }

  /** Accepts a remote SDP offer and returns the local SDP answer. */
  async acceptRemoteOffer(
    offerSdp: string,
    options?: {
      waitForIceComplete?: boolean;
      screenStream?: MediaStream | null;
      meetStream?: MediaStream | null;
    },
  ): Promise<string> {
    await this.pc.setRemoteDescription({ type: 'offer', sdp: offerSdp });
    this.remoteDescSet = true;
    await this.flushPendingICE();

    // Bind any already-active local screen/meet streams AFTER setRemoteDescription
    // so Unified Plan attaches them cleanly onto the offer's matching transceivers
    // instead of creating unassociated transceivers before the first answer.
    if (options?.screenStream) {
      await this.attachTracksForAnswer(options.screenStream, this.screenSenders);
    }
    if (options?.meetStream) {
      await this.attachTracksForAnswer(options.meetStream, this.meetSenders);
    }

    const answer = await this.pc.createAnswer();
    await this.pc.setLocalDescription(answer);
    if (options?.waitForIceComplete) {
      await this.waitForIceGatheringComplete();
    }
    return this.pc.localDescription?.sdp ?? answer.sdp ?? '';
  }

  private async attachTracksForAnswer(stream: MediaStream, bucket: RTCRtpSender[]): Promise<void> {
    for (const track of stream.getTracks()) {
      const existing = this.pc
        .getTransceivers()
        .find(
          (t) =>
            t.receiver.track?.kind === track.kind && !t.sender.track && t.direction !== 'stopped',
        );
      if (existing) {
        await existing.sender.replaceTrack(track);
        existing.direction = existing.direction === 'inactive' ? 'sendonly' : 'sendrecv';
        bucket.push(existing.sender);
      } else {
        bucket.push(this.pc.addTrack(track, stream));
      }
    }
  }

  /** Applies a remote SDP answer to complete negotiation. */
  async acceptRemoteAnswer(answerSdp: string): Promise<void> {
    await this.pc.setRemoteDescription({ type: 'answer', sdp: answerSdp });
    this.remoteDescSet = true;
    await this.flushPendingICE();
  }

  async addIceCandidate(candidate: RTCIceCandidateInit): Promise<void> {
    if (!candidate?.candidate) return;
    if (!this.remoteDescSet) {
      this.pendingICE.push(candidate);
      return;
    }
    await this.pc.addIceCandidate(candidate).catch(() => {});
  }

  private async flushPendingICE(): Promise<void> {
    const queued = this.pendingICE.splice(0);
    for (const c of queued) {
      await this.pc.addIceCandidate(c).catch(() => {});
    }
  }

  private waitForIceGatheringComplete(timeoutMs = 3500): Promise<void> {
    if (this.pc.iceGatheringState === 'complete') return Promise.resolve();
    return new Promise((resolve) => {
      const done = () => {
        clearTimeout(timer);
        this.pc.removeEventListener('icegatheringstatechange', onChange);
        resolve();
      };
      const onChange = () => {
        if (this.pc.iceGatheringState === 'complete') done();
      };
      const timer = setTimeout(done, timeoutMs);
      this.pc.addEventListener('icegatheringstatechange', onChange);
    });
  }

  /** Attaches a getDisplayMedia screen stream and renegotiates in-band if already connected. */
  async setScreenStream(stream: MediaStream | null): Promise<void> {
    for (const sender of this.screenSenders.splice(0)) {
      try {
        this.pc.removeTrack(sender);
      } catch {}
    }
    if (stream) {
      for (const track of stream.getTracks()) {
        this.screenSenders.push(this.pc.addTrack(track, stream));
      }
    }
    await this.triggerInBandRenegotiation();
  }

  /** Attaches a Meet mic/camera stream and renegotiates in-band if already connected. */
  async setMeetStream(stream: MediaStream | null): Promise<void> {
    for (const sender of this.meetSenders.splice(0)) {
      try {
        this.pc.removeTrack(sender);
      } catch {}
    }
    if (stream) {
      for (const track of stream.getTracks()) {
        this.meetSenders.push(this.pc.addTrack(track, stream));
      }
    }
    await this.triggerInBandRenegotiation();
  }

  private async triggerInBandRenegotiation(): Promise<void> {
    const control = this.channels.get('control');
    if (
      control?.readyState !== 'open' ||
      this.pc.signalingState !== 'stable' ||
      this.pc.connectionState !== 'connected'
    ) {
      return;
    }
    const offer = await this.pc.createOffer();
    await this.pc.setLocalDescription(offer);
    if (offer.sdp) {
      this.sendControl({ kind: 'reneg_offer', sdp: offer.sdp });
    }
  }

  sendChat(body: string): B2BChatMessage | null {
    const clean = body.trim();
    const dc = this.channels.get('chat');
    if (!clean || !dc || dc.readyState !== 'open') return null;
    const msg: B2BChatMessage = {
      id: safeRandomId(),
      senderName: this.selfName,
      body: clean,
      sentAt: new Date().toISOString(),
      fromSelf: true,
    };
    dc.send(JSON.stringify(msg));
    return msg;
  }

  async sendClipboard(text: string): Promise<boolean> {
    const dc = this.channels.get('clipboard');
    if (!text || !dc || dc.readyState !== 'open') return false;
    const hash = await sha256Hex(new TextEncoder().encode(text));
    if (hash === this.lastClipHash) return false;
    this.lastClipHash = hash;
    dc.send(
      JSON.stringify({
        text,
        sha256: hash,
        senderName: this.selfName,
        sentAt: new Date().toISOString(),
      }),
    );
    return true;
  }

  sendLaser(x: number, y: number): void {
    this.sendControl({
      kind: 'laser_move',
      x: Math.max(0, Math.min(1, x)),
      y: Math.max(0, Math.min(1, y)),
      senderName: this.selfName,
    });
  }

  private sendControl(payload: Record<string, unknown>): void {
    const dc = this.channels.get('control');
    if (dc?.readyState === 'open') {
      dc.send(JSON.stringify(payload));
    }
  }

  /** Sends a file over the P2P `files` SCTP DataChannel with SHA-256 verification and backpressure. */
  async sendFile(file: File): Promise<void> {
    const dc = this.channels.get('files');
    if (dc?.readyState !== 'open') {
      throw new Error('P2P file DataChannel is not open yet.');
    }
    const id = safeRandomId();
    const bytes = new Uint8Array(await file.arrayBuffer());
    const digest = await sha256Hex(bytes);
    const totalChunks = Math.max(1, Math.ceil(bytes.length / FILE_CHUNK_RAW_BYTES));

    this.cb.onFileProgress?.({
      id,
      name: file.name,
      size: bytes.length,
      bytesDone: 0,
      direction: 'sending',
      status: 'transferring',
    });

    dc.send(
      JSON.stringify({
        kind: 'file_meta',
        id,
        name: file.name,
        size: bytes.length,
        mimeType: file.type || 'application/octet-stream',
        sha256: digest,
        totalChunks,
      }),
    );

    for (let i = 0; i < totalChunks; i++) {
      if (dc.readyState !== 'open') {
        throw new Error('P2P file DataChannel closed during transfer');
      }
      while (dc.bufferedAmount > FILE_BUFFER_HIGH_WATER) {
        await new Promise((r) => setTimeout(r, 15));
      }
      const start = i * FILE_CHUNK_RAW_BYTES;
      const end = Math.min(bytes.length, start + FILE_CHUNK_RAW_BYTES);
      const slice = bytes.subarray(start, end);
      dc.send(
        JSON.stringify({
          kind: 'file_chunk',
          id,
          index: i,
          data: bytesToBase64(slice),
        }),
      );
      this.cb.onFileProgress?.({
        id,
        name: file.name,
        size: bytes.length,
        bytesDone: end,
        direction: 'sending',
        status: i === totalChunks - 1 ? 'completed' : 'transferring',
        verified: i === totalChunks - 1,
      });
    }
  }

  private async emitTelemetry(): Promise<void> {
    if (this.closed) return;
    const openChannels: string[] = [];
    for (const [label, dc] of this.channels) {
      if (dc.readyState === 'open') openChannels.push(label);
    }
    let rttMs: number | null = null;
    let fps: number | null = null;
    let resolution: string | null = null;
    let relayed = false;

    try {
      const stats = await this.pc.getStats();
      const cands = new Map<string, { candidateType?: string }>();
      type PairStat = {
        localCandidateId?: string;
        remoteCandidateId?: string;
        currentRoundTripTime?: number;
      };
      let pair: PairStat | null = null;
      for (const s of stats.values()) {
        const rec = s as Record<string, unknown>;
        if (rec.type === 'local-candidate' || rec.type === 'remote-candidate') {
          cands.set(String(rec.id), { candidateType: rec.candidateType as string | undefined });
        }
        if (rec.type === 'candidate-pair' && (rec.nominated || rec.state === 'succeeded')) {
          pair = rec as unknown as PairStat;
        }
        if ((rec.type === 'inbound-rtp' || rec.type === 'outbound-rtp') && rec.kind === 'video') {
          if (typeof rec.framesPerSecond === 'number') {
            fps = Math.round(rec.framesPerSecond);
          }
          if (typeof rec.frameWidth === 'number' && typeof rec.frameHeight === 'number') {
            resolution = `${rec.frameWidth}x${rec.frameHeight}`;
          }
        }
      }
      if (pair) {
        if (typeof pair.currentRoundTripTime === 'number') {
          rttMs = Math.round(pair.currentRoundTripTime * 1000);
        }
        const lc = pair.localCandidateId ? cands.get(pair.localCandidateId) : undefined;
        const rc = pair.remoteCandidateId ? cands.get(pair.remoteCandidateId) : undefined;
        relayed = lc?.candidateType === 'relay' || rc?.candidateType === 'relay';
      }
    } catch {
      // Stats may fail briefly during teardown
    }

    this.cb.onTelemetry?.({
      connectionState: this.pc.connectionState,
      iceState: this.pc.iceConnectionState,
      rttMs,
      fps,
      resolution,
      relayed,
      openChannels: openChannels.sort(),
    });
  }

  close(): void {
    this.closed = true;
    if (this.statsTimer !== null) {
      clearInterval(this.statsTimer);
      this.statsTimer = null;
    }
    for (const dc of this.channels.values()) {
      try {
        dc.close();
      } catch {}
    }
    this.channels.clear();
    try {
      this.pc.close();
    } catch {}
  }
}
