import {
  type AnnotationEvent,
  type ChatMessage,
  type ClipboardEvent,
  type ControlMessage,
  type CursorShapeEvent,
  type DisplayMatchRequest,
  type DisplayMatchResult,
  encodeInputBinary,
  type InputEvent,
  type LatencyProbe,
  type PeerQualityStats,
  PROTOCOL_VERSION,
  type QualityOverridePayload,
  type RemoteCursorEvent,
  type RoomShareControlState,
  type SignalEnvelope,
  type TransferRecord,
} from '@tailassist/protocol';
import { api } from './api';
import { loadPreferredDevices, savePreferredDevice } from './audio/devices';
import {
  isNoiseSuppressionSupported,
  loadNoiseSuppressionMode,
  MicNoiseSuppressionPipeline,
  type NoiseSuppressionMode,
  saveNoiseSuppressionMode,
} from './audio/noiseSuppression';
import { type ClipboardPayload, createClipboardEvent } from './clipboard';
import { decodeDataChannelText } from './dataChannel';
import { measuredViewerRefresh, measureViewerRefreshOnce } from './displayRefresh';
import {
  type CameraSendPlan,
  type CameraSimulcastEncoding,
  cameraSendPlan,
  cameraSimulcastEncodings,
  captureCameraWithFallback,
  linkCondition,
  SCREEN_CAPTURE_CONSTRAINTS,
  SCREEN_SHARE_INITIAL_RUNG,
  sameCameraSendPlan,
  sameCameraSimulcastEncodings,
  screenShareEncoding,
} from './mediaQuality';
import { parseMeetStreamPeerId, parseScreenStreamPeerId } from './meet';
import { loadRemoteControlPrefs, type RemoteControlPrefs } from './remotePrefs';
import {
  detectViewerVideoCapabilities,
  isWebKitBrowser,
  prefersZeroPlayoutDelay,
  rankMeetCameraCodecs,
  rankReceiveVideoCodecs,
  recommendedPlayoutDelaySec,
  screenPlayoutDelaySec,
  upgradeOfferVideoLevels,
} from './sdp';
import { SignalingSocket, type SignalingSocketState } from './ws';

export { decodeDataChannelText };
export const DATA_CHANNEL_LABELS = [
  'control',
  'input',
  'clipboard',
  'chat',
  'files',
  'filedata',
] as const;
export type DataChannelName = (typeof DATA_CHANNEL_LABELS)[number];

/** A host's `latency_stats` answer and when it arrived on `performance.now()`. */
export interface LatencyProbeReply {
  probe: LatencyProbe;
  receivedMs: number;
}

const FILE_DATA_OP_UPLOAD_CHUNK = 0x01;
const FILE_DATA_OP_DOWNLOAD_CHUNK = 0x02;
const FILE_DATA_DEFAULT_CHUNK_BYTES = 64 * 1024;
const FILE_DATA_READ_BLOCK_BYTES = 1024 * 1024;
const FILE_DATA_HIGH_WATER_BYTES = 4 * 1024 * 1024;
const FILE_DATA_LOW_WATER_BYTES = 512 * 1024;
const FILE_DATA_MAX_DOWNLOADS = 4;
// A DataChannel does not support pausing incoming messages. Stop the direct
// attempt if a slow disk falls behind by 64 frames (at most 4 MiB).
const FILE_DATA_MAX_QUEUED_FRAMES = 64;
const FILE_DATA_MIN_CHUNK_BYTES = 16 * 1024;
const FILE_DATA_UPLOAD_IDLE_MS = 30_000;
const FILE_DATA_DOWNLOAD_IDLE_MS = 20_000;

interface FileDataControlMsg {
  kind?: string;
  v?: number;
  max_chunk?: number;
  id?: string;
  request_id?: string;
  offset?: number;
  bytes?: number;
  size?: number;
  status?: string;
  code?: string;
  error?: string;
}

interface ActiveFileUpload {
  size: number;
  sentBytes: number;
  ackedBytes: number;
  status: string;
  error: string | null;
  code: string | null;
  done: boolean;
  onAck?: (bytes: number, status: string) => void;
  resolveDone: () => void;
}

interface ActiveFileDownload {
  requestId: string;
  expectedSize: number;
  received: number;
  receive: (chunk: Uint8Array<ArrayBuffer>) => boolean;
  idleTimer: number | null;
  expiresAt: number;
  resolve: (complete: boolean) => void;
}

const fileDataTextEncoder = new TextEncoder();
const fileDataTextDecoder = new TextDecoder();

// RTCDataChannel.send snapshots the bytes synchronously. Keep one frame per
// upload and rewrite only the offset and payload for subsequent messages.
function createUploadEncoder(transferIdBytes: Uint8Array, maxPayload: number) {
  const idLen = transferIdBytes.byteLength;
  const headerLen = 2 + idLen + 8;
  const frame = new Uint8Array(headerLen + maxPayload);
  frame[0] = FILE_DATA_OP_UPLOAD_CHUNK;
  frame[1] = idLen;
  frame.set(transferIdBytes, 2);
  const view = new DataView(frame.buffer, frame.byteOffset, frame.byteLength);
  return (offset: number, chunk: Uint8Array) => {
    view.setUint32(2 + idLen, Math.floor(offset / 0x100000000), false);
    view.setUint32(6 + idLen, offset >>> 0, false);
    frame.set(chunk, headerLen);
    return chunk.byteLength === maxPayload
      ? frame
      : frame.subarray(0, headerLen + chunk.byteLength);
  };
}

function decodeFileDataBinaryFrame(buf: ArrayBuffer): {
  op: number;
  transferId: string;
  offset: number;
  chunk: Uint8Array<ArrayBuffer>;
} | null {
  if (buf.byteLength < 11) return null;
  const bytes = new Uint8Array(buf);
  const op = bytes[0] ?? 0;
  const idLen = bytes[1] ?? 0;
  const headerLen = 2 + idLen + 8;
  if (idLen === 0 || idLen > 64 || buf.byteLength < headerLen) return null;
  const transferId = fileDataTextDecoder.decode(bytes.subarray(2, 2 + idLen));
  const view = new DataView(buf);
  const hi = view.getUint32(2 + idLen, false);
  const lo = view.getUint32(6 + idLen, false);
  const offset = hi * 0x100000000 + lo;
  return {
    op,
    transferId,
    offset,
    chunk: bytes.subarray(headerLen),
  };
}

export const HOST_PEER_ID = 'p_host';
export const HOST_SCREEN_PUBLISHER_ID = 'p_host_share';
export const HOST_MEET_PEER_ID = 'p_host_meet';
export const PEER_SCREEN_PUBLISHER_PREFIX = 'p_share_';

/**
 * Soft ceiling on a DataChannel's outbound queue before high-frequency pointer
 * motion starts coalescing instead of queueing. Discrete clicks, key presses,
 * and wheel ticks are never dropped, so input ordering stays intact.
 */
const INPUT_BACKPRESSURE_BYTES = 4096;
const INPUT_LOW_WATER_BYTES = 1024;

/**
 * Automatic PeerConnection rebuild budget. A host restart, a Tailscale tunnel
 * change, or a NAT rebind can leave ICE permanently failed while signaling is
 * already back, and only a fresh offer/answer cycle recovers from that.
 */
const PEER_REBUILD_BASE_MS = 750;
const PEER_REBUILD_MAX_MS = 8000;
const PEER_REBUILD_WINDOW_MS = 120_000;
const PEER_DISCONNECTED_GRACE_MS = 1500;

export interface MeetPeerStream {
  peerId: string;
  stream: MediaStream;
  hasVideo: boolean;
  hasAudio: boolean;
}

export interface MeetLocalState {
  joined: boolean;
  micOn: boolean;
  camOn: boolean;
  localStream: MediaStream | null;
  error: string | null;
}

export const INITIAL_MEET_LOCAL: MeetLocalState = {
  joined: false,
  micOn: false,
  camOn: false,
  localStream: null,
  error: null,
};

const DEFAULT_ICE_SERVERS: RTCIceServer[] = [{ urls: 'stun:stun.l.google.com:19302' }];

/**
 * Resolves the STUN/TURN servers the host is configured with. Guest Browser
 * (Funnel) sessions need these to traverse NAT; a host that has STUN disabled
 * deliberately returns an empty list, which is honoured. The built-in default
 * is only used when the host predates `GET /api/ice` or the request fails.
 */
async function resolveICEServers(
  roomId: string,
  token: string,
  participantId?: string,
): Promise<RTCIceServer[]> {
  try {
    const res = await api.getICEServers(roomId, token, participantId);
    return (res.ice_servers ?? [])
      .filter((server) => Array.isArray(server.urls) && server.urls.length > 0)
      .map((server) => ({
        urls: server.urls,
        ...(server.username ? { username: server.username } : {}),
        ...(server.credential ? { credential: server.credential } : {}),
      }));
  } catch {
    return DEFAULT_ICE_SERVERS;
  }
}

export interface WebRTCSessionSnapshot {
  wsState: SignalingSocketState;
  connectionState: RTCPeerConnectionState | 'idle';
  iceState: RTCIceConnectionState | 'new';
  openChannels: DataChannelName[];
  inputGranted: boolean;
  /** A short-lived receipt, never a permission or a live lock-state signal. */
  recentLockedPointerMove: boolean;
  inputSentCount: number;
  inputDeniedCount: number;
  qualityOverride: string;
  hostStats: PeerQualityStats | null;
  localRttMs: number | null;
  localCandidateType: string;
  relayed: boolean;
  activeCodec?: string;
  activeHDR?: boolean;
  videoWidth?: number;
  videoHeight?: number;
  videoFps?: number;
  hostSupportsHEVC?: boolean;
  hostSupportsHDR?: boolean;
  hostSupportsAV1?: boolean;
  hostSupportsChroma444?: boolean;
  lastControlNotice: string | null;
  error: string | null;
}

export interface TailAssistWebRTCOptions {
  roomId: string;
  participantId: string;
  token: string;
  /** When false (used by p_host_meet), skips recvonly host screen tracks and only participates in Mini-SFU Meet. */
  recvScreen?: boolean;
  onSnapshot: (snap: WebRTCSessionSnapshot) => void;
  onRemoteStream?: (stream: MediaStream) => void;
  onPeerScreenStream?: (sharerId: string, stream: MediaStream | null) => void;
  onRoomState?: (state: RoomShareControlState) => void;
  onPeerControlRequest?: (req: { senderId: string; senderName: string; targetId: string }) => void;
  onPeerInput?: (senderId: string, ev: InputEvent, senderName?: string) => void;
  onRemoteCursor?: (ev: RemoteCursorEvent) => void;
  onCursorShape?: (shape: CursorShapeEvent) => void;
  onCursorVisibility?: (show: boolean) => void;
  onMeetStreams?: (peers: MeetPeerStream[]) => void;
  onMeetLocalChange?: (local: MeetLocalState) => void;
  onApprovalChanged?: (state: string) => void;
  onRoomClosed?: (reason: string) => void;
  onChatMessage?: (msg: ChatMessage) => void;
  onClipboardEvent?: (ev: ClipboardEvent) => void;
  onFileTransfer?: (tr: TransferRecord) => void;
  onAnnotation?: (ev: AnnotationEvent) => void;
}

interface SDPPayload {
  sdp?: string;
}

/**
 * Browser WebRTC engine negotiating 1-on-1 screen/audio tracks and the 5
 * canonical SCTP DataChannels directly against the TailConnect Go Pion host.
 */
export class TailAssistWebRTC {
  private readonly opts: TailAssistWebRTCOptions;
  private socket: SignalingSocket | null = null;
  private pc: RTCPeerConnection | null = null;
  private channels = new Map<DataChannelName, RTCDataChannel>();
  private pendingICE: RTCIceCandidateInit[] = [];
  private remoteDescSet = false;
  private statsTimer: number | null = null;
  private lockedPointerTimer: number | null = null;
  private offerStarted = false;
  private remoteStream: MediaStream | null = null;
  private peerScreenStreams = new Map<string, MediaStream>();
  private meetStreams = new Map<string, MediaStream>();
  private localMeetStream: MediaStream | null = null;
  private localMicSender: RTCRtpSender | null = null;
  private localCamSender: RTCRtpSender | null = null;
  private cameraPlan: CameraSendPlan | null = null;
  private cameraSimulcast: CameraSimulcastEncoding[] | null = null;
  private roomPeerCount: number | null = null;
  /** Only choices that could not be sent survive until the next open. */
  private pendingQualityOverride: string | null = null;
  private micPipeline: MicNoiseSuppressionPipeline | null = null;
  private meetLocal: MeetLocalState = { ...INITIAL_MEET_LOCAL };
  private sigChain: Promise<void> = Promise.resolve();
  private roomClosedFired = false;
  private displayMatchWaiter: ((result: DisplayMatchResult | null) => void) | null = null;
  private latencyWaiters = new Map<number, (reply: LatencyProbeReply | null) => void>();
  /** Latest pointer position held back while the unordered input channel is congested. */
  private pendingMove: InputEvent | null = null;
  /** True once disconnect() has run; suppresses any late rebuild timers. */
  private disposed = false;
  private rebuildTimer: number | null = null;
  private rebuildAttempts = 0;
  private rebuildEpisodeStartedAt: number | null = null;
  /** Local Meet tracks to re-publish onto a rebuilt PeerConnection before its first offer. */
  private pendingLocalTracks: {
    mic: MediaStreamTrack | null;
    cam: MediaStreamTrack | null;
  } | null = null;
  private hostFileDataReady = false;
  private hostFileDataMaxChunk = FILE_DATA_DEFAULT_CHUNK_BYTES;
  private fileDataLowWaiters = new Set<() => void>();
  private activeFileUploads = new Map<string, ActiveFileUpload>();
  private activeFileDownloads = new Map<string, ActiveFileDownload>();

  private snap: WebRTCSessionSnapshot = {
    wsState: 'closed',
    connectionState: 'idle',
    iceState: 'new',
    openChannels: [],
    inputGranted: false,
    recentLockedPointerMove: false,
    inputSentCount: 0,
    inputDeniedCount: 0,
    qualityOverride: 'auto',
    hostStats: null,
    localRttMs: null,
    localCandidateType: '',
    relayed: false,
    lastControlNotice: null,
    error: null,
  };

  constructor(opts: TailAssistWebRTCOptions) {
    this.opts = opts;
  }

  connect(): void {
    this.disconnect();
    this.disposed = false;
    this.update({ error: null, lastControlNotice: null });

    this.socket = new SignalingSocket({
      roomId: this.opts.roomId,
      participantId: this.opts.participantId,
      token: this.opts.token,
      onStateChange: (wsState) => {
        this.update({ wsState });
        if (wsState === 'connected' && !this.offerStarted) {
          void this.startPeerNegotiation();
        }
      },
      onMessage: (env) => {
        void this.handleSignal(env);
      },
    });
    this.socket.connect();
  }

  /**
   * Encodes `ev` as a compact binary HID frame when the event targets the room
   * host, falling back to `null` for peer-targeted input and for events with no
   * binary representation (`type_text`, `release_all`).
   *
   * The fixed-size frames carry no routing metadata, and the server treats an
   * empty `target_id` exactly like `p_host`, so host-targeted events are
   * re-encoded without `target_id`/`display_id`. `display_id` is unused on the
   * host injection path, so dropping it changes no behaviour.
   */
  private encodeBinaryInput(ev: InputEvent): ArrayBuffer | null {
    if (ev.target_id && ev.target_id !== HOST_PEER_ID) return null;
    if (ev.display_id) {
      return encodeInputBinary({ ...ev, target_id: undefined, display_id: undefined });
    }
    return encodeInputBinary(ev.target_id ? { ...ev, target_id: undefined } : ev);
  }

  /** Sends a pointer move over the unordered `input` channel, honoring backpressure. */
  private sendPointerMove(ev: InputEvent): boolean {
    const ch = this.channels.get('input');
    if (ch?.readyState !== 'open') return false;
    if (ch.bufferedAmount >= INPUT_BACKPRESSURE_BYTES) {
      // Latest position wins: hold the newest move until the queue drains so a
      // congested link never accumulates a backlog of stale cursor positions.
      this.pendingMove = ev;
      return true;
    }
    this.pendingMove = null;
    const binary = this.encodeBinaryInput(ev);
    if (binary) ch.send(binary);
    else ch.send(JSON.stringify(ev));
    this.snap = { ...this.snap, inputSentCount: this.snap.inputSentCount + 1 };
    return true;
  }

  /** Flushes any held pointer move so discrete events never overtake it. */
  private flushPendingMove(): void {
    const pending = this.pendingMove;
    if (!pending) return;
    this.pendingMove = null;
    this.sendPointerMove(pending);
  }

  sendInput(ev: InputEvent): boolean {
    // Route discrete clicks, key presses, wheel scrolls, text typing, and release_all
    // over the reliable ordered 'control' channel so packet loss can never drop mouse_up
    // or key_up events. Keep high-frequency mouse_move on unordered 'input' for lowest latency.
    if (ev.kind === 'mouse_move') {
      return this.sendPointerMove(ev);
    }

    this.flushPendingMove();

    const ctrl = this.channels.get('control');
    if (ctrl?.readyState === 'open') {
      const binary = this.encodeBinaryInput(ev);
      if (binary) {
        ctrl.send(binary);
      } else {
        ctrl.send(
          JSON.stringify({
            kind: 'input_reliable',
            input: ev,
            sent_at: new Date().toISOString(),
          } satisfies ControlMessage),
        );
      }
      this.snap = { ...this.snap, inputSentCount: this.snap.inputSentCount + 1 };
      return true;
    }

    const ch = this.channels.get('input');
    if (ch?.readyState !== 'open') return false;
    ch.send(JSON.stringify(ev));
    this.snap = { ...this.snap, inputSentCount: this.snap.inputSentCount + 1 };
    return true;
  }

  sendControl(msg: ControlMessage): boolean {
    const ch = this.channels.get('control');
    if (ch?.readyState !== 'open') return false;
    ch.send(JSON.stringify({ ...msg, sent_at: new Date().toISOString() }));
    return true;
  }

  /** Sends an HID input event targeted at a specific sharing member ("p_host" or "p_xxx"). */
  sendPeerInput(targetId: string, ev: InputEvent): boolean {
    return this.sendInput({ ...ev, target_id: targetId });
  }

  /** Announces this participant's screen-sharing state and remote-control capability. */
  announceScreenShare(sharing: boolean, canRemoteControl: boolean): boolean {
    return this.sendControl({
      kind: 'screen_share_update',
      sharing,
      can_remote_control: canRemoteControl,
    });
  }

  /** Grants or revokes remote control of THIS participant's shared screen to controllerId. */
  setPeerControlGrant(controllerId: string, granted: boolean): boolean {
    return this.sendControl({
      kind: 'peer_control_grant',
      controller_id: controllerId,
      input_granted: granted,
    });
  }

  /** Announces authoritative Meet mic/camera enabled state so remote tiles update immediately. */
  sendMediaState(micOn: boolean, camOn: boolean): boolean {
    return this.sendControl({
      kind: 'media_state',
      mic_on: micOn,
      cam_on: camOn,
    });
  }

  /** Asks the active screen sharer (Host or Peer) to grant mouse & keyboard control. */
  requestControl(targetId?: string): boolean {
    return this.sendControl({
      kind: 'control_request',
      ...(targetId ? { target_id: targetId } : {}),
    });
  }

  /**
   * Emits a collaborative laser pointer or freehand annotation event. Uses the
   * open WebRTC `control` DataChannel when available for sub-10ms P2P delivery
   * and falls back seamlessly to the room signaling WebSocket.
   */
  sendAnnotation(ev: AnnotationEvent): boolean {
    const stamped: AnnotationEvent = {
      ...ev,
      sent_at: new Date().toISOString(),
    };
    if (this.sendControl({ kind: 'annotation', annotation: stamped })) {
      return true;
    }
    if (this.socket) {
      return this.socket.send({
        version: PROTOCOL_VERSION,
        type: 'annotation',
        room_id: this.opts.roomId,
        sender_id: this.opts.participantId,
        sent_at: stamped.sent_at ?? new Date().toISOString(),
        payload: stamped,
      });
    }
    return false;
  }

  /**
   * The live peer connection, or null before negotiation starts / after
   * teardown. Callers that poll `getStats()` (the stream HUD) resolve it at
   * poll time rather than holding a stale reference.
   */
  getPeerConnection(): RTCPeerConnection | null {
    return this.pc;
  }

  sendChat(body: string, senderName: string): boolean {
    const ch = this.channels.get('chat');
    if (ch?.readyState !== 'open') return false;
    const msg: ChatMessage = {
      message_id: `msg_${Date.now()}`,
      room_id: this.opts.roomId,
      sender_id: this.opts.participantId,
      sender_name: senderName,
      body,
      sent_at: new Date().toISOString(),
    };
    ch.send(JSON.stringify(msg));
    return true;
  }

  /**
   * Reports whether this peer has an open, direct P2P WebRTC `filedata`
   * DataChannel supported by the host (bypassing Tailscale Funnel HTTP relays).
   */
  async canUseDirectFileData(): Promise<boolean> {
    const dc = this.channels.get('filedata');
    if (dc?.readyState !== 'open' || !this.hostFileDataReady) {
      return false;
    }
    if (!this.snap.localCandidateType && this.pc) {
      await this.pollLocalStats();
    }
    if (
      this.channels.get('filedata') !== dc ||
      dc.readyState !== 'open' ||
      !this.hostFileDataReady
    ) {
      return false;
    }
    return !this.snap.relayed;
  }

  /**
   * Streams an approved file upload directly over the P2P WebRTC SCTP
   * `filedata` DataChannel. Returns `completed: false` with the last
   * host-acknowledged offset if the channel drops so the caller can resume
   * seamlessly over HTTP chunks.
   */
  async uploadFileDirect(
    transferId: string,
    file: File,
    startOffset: number,
    onProgress?: (bytes: number) => void,
  ): Promise<{
    completed: boolean;
    bytes: number;
    status?: string;
    error?: string;
    fallbackToHttp?: boolean;
    checkServerOffset?: boolean;
  }> {
    if (!Number.isSafeInteger(startOffset) || startOffset < 0 || startOffset > file.size) {
      return { completed: false, bytes: 0, error: 'Invalid file upload offset' };
    }
    if (!(await this.canUseDirectFileData())) {
      return { completed: false, bytes: startOffset, fallbackToHttp: true };
    }
    const dc = this.channels.get('filedata');
    if (dc?.readyState !== 'open') {
      return { completed: false, bytes: startOffset, fallbackToHttp: true };
    }
    if (this.activeFileUploads.has(transferId)) {
      return { completed: false, bytes: startOffset, error: 'File already uploading' };
    }

    const idBytes = fileDataTextEncoder.encode(transferId);
    if (idBytes.byteLength === 0 || idBytes.byteLength > 64) {
      return { completed: false, bytes: startOffset, fallbackToHttp: true };
    }

    const sctpLimit = this.pc?.sctp?.maxMessageSize;
    const maxFramePayload = Math.min(
      this.hostFileDataMaxChunk,
      FILE_DATA_DEFAULT_CHUNK_BYTES,
      sctpLimit && sctpLimit > 0
        ? Math.floor(sctpLimit) - (2 + idBytes.byteLength + 8)
        : FILE_DATA_DEFAULT_CHUNK_BYTES,
    );
    if (
      maxFramePayload < FILE_DATA_MIN_CHUNK_BYTES ||
      (file.size > 0 && startOffset === file.size)
    ) {
      return {
        completed: false,
        bytes: startOffset,
        fallbackToHttp: true,
        checkServerOffset: startOffset === file.size,
      };
    }

    let resolveDone!: () => void;
    const donePromise = new Promise<void>((res) => {
      resolveDone = res;
    });
    const tracker: ActiveFileUpload = {
      size: file.size,
      sentBytes: startOffset,
      ackedBytes: startOffset,
      status: 'in_progress',
      error: null,
      code: null,
      done: false,
      onAck: (bytes, status) => {
        if (status === 'completed') {
          tracker.done = true;
          tracker.resolveDone();
        }
        onProgress?.(bytes);
      },
      resolveDone,
    };
    this.activeFileUploads.set(transferId, tracker);

    try {
      let offset = startOffset;
      let lastReportAt = 0;

      try {
        const encode = createUploadEncoder(
          idBytes,
          Math.min(maxFramePayload, file.size - startOffset),
        );
        if (file.size === 0) {
          dc.send(encode(0, new Uint8Array(0)));
        }
        sending: while (offset < file.size) {
          if (tracker.done || tracker.error || dc.readyState !== 'open') {
            break;
          }
          const blockEnd = Math.min(offset + FILE_DATA_READ_BLOCK_BYTES, file.size);
          const blockBuf = await file.slice(offset, blockEnd).arrayBuffer();
          if (blockBuf.byteLength !== blockEnd - offset) break;
          const block = new Uint8Array(blockBuf);
          let pos = 0;

          while (pos < block.byteLength) {
            if (tracker.done || tracker.error || dc.readyState !== 'open') {
              break;
            }
            if (dc.bufferedAmount >= FILE_DATA_HIGH_WATER_BYTES) {
              const ok = await this.waitForFileDataDrain(dc, tracker);
              if (!ok) break sending;
              continue;
            }
            const sliceEnd = Math.min(pos + maxFramePayload, block.byteLength);
            const frame = encode(offset, block.subarray(pos, sliceEnd));
            dc.send(frame);
            const step = sliceEnd - pos;
            offset += step;
            tracker.sentBytes = offset;
            pos = sliceEnd;

            const now = performance.now();
            if (onProgress && now - lastReportAt >= 120) {
              lastReportAt = now;
              const estDelivered = Math.max(
                tracker.ackedBytes,
                Math.min(file.size - 1, Math.max(0, offset - dc.bufferedAmount)),
              );
              onProgress(estDelivered);
            }
          }
        }
      } catch {
        tracker.error = 'Direct P2P upload interrupted';
      }

      // Wait for host SHA-256 finalization ack (extend while SCTP queue drains).
      if (offset === file.size && !tracker.done && !tracker.error && dc.readyState === 'open') {
        await new Promise<void>((res) => {
          let settled = false;
          const finish = () => {
            if (settled) return;
            settled = true;
            window.clearInterval(poll);
            res();
          };
          let idleMs = 0;
          let lastBuffered = dc.bufferedAmount;
          const poll = window.setInterval(() => {
            if (tracker.done || tracker.error || dc.readyState !== 'open') {
              finish();
              return;
            }
            const cur = dc.bufferedAmount;
            if (onProgress && file.size > 0) {
              const est = Math.max(
                tracker.ackedBytes,
                Math.min(file.size - 1, Math.max(0, file.size - cur)),
              );
              onProgress(est);
            }
            if (cur < lastBuffered) {
              lastBuffered = cur;
              idleMs = 0;
            } else {
              idleMs += 200;
              if (idleMs >= FILE_DATA_UPLOAD_IDLE_MS) {
                finish();
              }
            }
          }, 200);
          void donePromise.then(finish);
        });
      }

      if (tracker.done && tracker.status === 'completed') {
        if (onProgress) onProgress(file.size);
        return { completed: true, bytes: file.size, status: 'completed' };
      }

      const terminal =
        tracker.status === 'cancelled' ||
        tracker.status === 'rejected' ||
        tracker.code === 'staging_quota' ||
        tracker.code === 'transfer_limit' ||
        tracker.code === 'sha256_mismatch';
      return {
        completed: false,
        bytes: tracker.ackedBytes,
        status: tracker.status,
        error: tracker.error ?? undefined,
        fallbackToHttp: !terminal,
        checkServerOffset: true,
      };
    } finally {
      if (this.activeFileUploads.get(transferId) === tracker) {
        this.activeFileUploads.delete(transferId);
      }
    }
  }

  // The reader can resume over HTTP from the last byte actually written.
  // Never retain a whole file here, even for multi-gigabyte transfers.
  openFileDownloadDirect(
    transferId: string,
    expectedSize: number,
  ): ReadableStream<Uint8Array<ArrayBuffer>> {
    const attempt = new AbortController();
    return new ReadableStream<Uint8Array<ArrayBuffer>>(
      {
        start: (controller) => {
          void this.receiveDirectFile(
            transferId,
            expectedSize,
            (chunk) => {
              if ((controller.desiredSize ?? 0) <= 0) return false;
              controller.enqueue(chunk);
              return true;
            },
            attempt.signal,
          ).then(
            (complete) => {
              if (attempt.signal.aborted) return;
              if (complete) controller.close();
              else controller.error(new Error('Direct download interrupted'));
            },
            (err) => controller.error(err),
          );
        },
        cancel: () => attempt.abort(),
      },
      { highWaterMark: FILE_DATA_MAX_QUEUED_FRAMES },
    );
  }

  private async receiveDirectFile(
    transferId: string,
    expectedSize: number,
    receive: ActiveFileDownload['receive'],
    signal: AbortSignal,
  ): Promise<boolean> {
    if (
      !Number.isSafeInteger(expectedSize) ||
      expectedSize < 0 ||
      signal.aborted ||
      !transferId ||
      fileDataTextEncoder.encode(transferId).length > 64
    ) {
      return false;
    }
    if (!(await this.canUseDirectFileData()) || signal.aborted) {
      return false;
    }
    const dc = this.channels.get('filedata');
    if (dc?.readyState !== 'open') {
      return false;
    }
    if (
      this.activeFileDownloads.has(transferId) ||
      this.activeFileDownloads.size >= FILE_DATA_MAX_DOWNLOADS
    ) {
      return false;
    }
    return await new Promise<boolean>((resolve) => {
      const requestId = crypto.getRandomValues(new Uint32Array(4)).join('-');
      const dl: ActiveFileDownload = {
        requestId,
        expectedSize,
        receive,
        received: 0,
        idleTimer: null,
        expiresAt: performance.now() + FILE_DATA_DOWNLOAD_IDLE_MS,
        resolve: (complete) => {
          if (this.activeFileDownloads.get(transferId) !== dl) return;
          if (dl.idleTimer !== null) {
            window.clearTimeout(dl.idleTimer);
            dl.idleTimer = null;
          }
          this.activeFileDownloads.delete(transferId);
          signal.removeEventListener('abort', cancel);
          if (!complete && dc.readyState === 'open') {
            try {
              dc.send(
                JSON.stringify({ kind: 'download_cancel', id: transferId, request_id: requestId }),
              );
            } catch {
              // A closed or saturated channel also has a server-side idle timeout.
            }
          }
          resolve(complete);
        },
      };
      const cancel = () => dl.resolve(false);
      signal.addEventListener('abort', cancel, { once: true });
      // Extend the deadline on receipt without allocating a timer per frame.
      const checkIdle = () => {
        const remaining = dl.expiresAt - performance.now();
        if (remaining <= 0) dl.resolve(false);
        else dl.idleTimer = window.setTimeout(checkIdle, remaining);
      };
      dl.idleTimer = window.setTimeout(checkIdle, FILE_DATA_DOWNLOAD_IDLE_MS);
      this.activeFileDownloads.set(transferId, dl);

      try {
        dc.send(
          JSON.stringify({
            kind: 'download_req',
            id: transferId,
            offset: 0,
            request_id: requestId,
          }),
        );
      } catch {
        dl.resolve(false);
      }
    });
  }

  private async waitForFileDataDrain(
    dc: RTCDataChannel,
    tracker: ActiveFileUpload,
  ): Promise<boolean> {
    let lastBuffered = dc.bufferedAmount;
    let lastProgress = performance.now();
    while (dc.readyState === 'open' && !tracker.done && !tracker.error) {
      const buffered = dc.bufferedAmount;
      if (buffered < FILE_DATA_HIGH_WATER_BYTES) return true;
      if (buffered < lastBuffered) lastProgress = performance.now();
      if (performance.now() - lastProgress >= FILE_DATA_UPLOAD_IDLE_MS) return false;
      lastBuffered = buffered;
      // Wakeups are only hints. A timeout or a competing sender can leave
      // the queue above its high-water mark.
      await new Promise<void>((resolve) => {
        const wake = () => {
          window.clearTimeout(timer);
          this.fileDataLowWaiters.delete(wake);
          resolve();
        };
        const timer = window.setTimeout(wake, 250);
        this.fileDataLowWaiters.add(wake);
      });
    }
    return false;
  }

  private wakeFileDataWaiters(): void {
    for (const wake of this.fileDataLowWaiters) wake();
  }

  private abortActiveFileDataTransfers(): void {
    this.hostFileDataReady = false;
    this.hostFileDataMaxChunk = FILE_DATA_DEFAULT_CHUNK_BYTES;
    for (const up of this.activeFileUploads.values()) {
      if (!up.done) up.error ??= 'Direct P2P connection closed';
      up.resolveDone();
    }
    this.wakeFileDataWaiters();
    this.activeFileUploads.clear();
    for (const dl of Array.from(this.activeFileDownloads.values())) {
      dl.resolve(false);
    }
    this.activeFileDownloads.clear();
  }

  private handleFileDataMessage(raw: unknown): void {
    if (typeof raw === 'string') {
      this.handleFileDataControlJSON(raw);
      return;
    }
    if (raw instanceof ArrayBuffer) {
      this.handleFileDataBuffer(raw);
      return;
    }
    if (typeof Blob !== 'undefined' && raw instanceof Blob) {
      const dc = this.channels.get('filedata');
      void raw
        .arrayBuffer()
        .then((buf) => {
          if (dc === this.channels.get('filedata')) this.handleFileDataBuffer(buf);
        })
        .catch(() => {});
    }
  }

  private handleFileDataBuffer(buf: ArrayBuffer): void {
    if (buf.byteLength === 0) return;
    const first = new Uint8Array(buf, 0, 1)[0];
    if (first === 0x7b /* '{' */) {
      this.handleFileDataControlJSON(fileDataTextDecoder.decode(buf));
      return;
    }
    const decoded = decodeFileDataBinaryFrame(buf);
    if (!decoded || decoded.op !== FILE_DATA_OP_DOWNLOAD_CHUNK) return;
    const dl = this.activeFileDownloads.get(decoded.transferId);
    if (!dl) return;
    const length = decoded.chunk.byteLength;
    if (
      decoded.offset !== dl.received ||
      length === 0 ||
      length > FILE_DATA_DEFAULT_CHUNK_BYTES ||
      length > dl.expectedSize - dl.received ||
      !dl.receive(decoded.chunk)
    ) {
      dl.resolve(false);
      return;
    }
    dl.received += length;
    dl.expiresAt = performance.now() + FILE_DATA_DOWNLOAD_IDLE_MS;
  }

  private handleFileDataControlJSON(raw: string): void {
    try {
      const msg = JSON.parse(raw) as FileDataControlMsg;
      switch (msg.kind) {
        case 'ready':
          this.hostFileDataReady = true;
          if (
            typeof msg.max_chunk === 'number' &&
            Number.isSafeInteger(msg.max_chunk) &&
            msg.max_chunk > 0
          ) {
            this.hostFileDataMaxChunk = msg.max_chunk;
          }
          break;
        case 'ack':
        case 'err':
          if (msg.id) {
            const up = this.activeFileUploads.get(msg.id);
            if (!up || up.done || up.error) break;
            // Go omits zero byte counts. A completion must confirm every
            // byte, including any previously acknowledged resume prefix.
            const bytes = msg.bytes === undefined ? 0 : msg.bytes;
            const validBytes =
              Number.isSafeInteger(bytes) && bytes >= up.ackedBytes && bytes <= up.sentBytes;
            if (msg.kind === 'ack') {
              if (
                validBytes &&
                ((msg.status === 'completed' && bytes === up.size) ||
                  (msg.status === 'in_progress' && bytes > 0 && bytes < up.size))
              ) {
                up.ackedBytes = bytes;
                up.status = msg.status;
                up.onAck?.(bytes, up.status);
                break;
              }
              up.error = 'Invalid direct upload acknowledgment';
            } else {
              if (validBytes) up.ackedBytes = bytes;
              if (msg.status === 'cancelled' || msg.status === 'rejected') up.status = msg.status;
              up.code = typeof msg.code === 'string' ? msg.code : 'transfer_error';
              up.error =
                typeof msg.error === 'string' && msg.error
                  ? msg.error
                  : 'Direct P2P file transfer failed';
            }
            up.resolveDone();
            this.wakeFileDataWaiters();
          }
          break;
        case 'download_done':
          if (msg.id) {
            const dl = this.activeFileDownloads.get(msg.id);
            if (dl && (!msg.request_id || msg.request_id === dl.requestId)) {
              const size = msg.size === undefined ? 0 : msg.size;
              if (dl.received === dl.expectedSize && size === dl.expectedSize) {
                dl.resolve(true);
              } else {
                dl.resolve(false);
              }
            }
          }
          break;
        case 'download_err':
          if (msg.id) {
            const dl = this.activeFileDownloads.get(msg.id);
            if (dl && (!msg.request_id || msg.request_id === dl.requestId)) dl.resolve(false);
          }
          break;
      }
    } catch {
      // ignore malformed filedata control message
    }
  }

  async sendClipboard(content: string | ClipboardPayload): Promise<boolean> {
    const ch = this.channels.get('clipboard');
    if (ch?.readyState !== 'open') return false;
    const payload =
      typeof content === 'string'
        ? { mimeType: 'text/plain' as const, data: new TextEncoder().encode(content) }
        : content;
    const ev = await createClipboardEvent(payload, this.opts.participantId);
    const raw = JSON.stringify(ev);
    // SCTP peers have different message limits. Larger payloads use the
    // authenticated resumable HTTP path through the caller's fallback.
    const limit = Math.min(60_000, this.pc?.sctp?.maxMessageSize || 60_000);
    if (new TextEncoder().encode(raw).byteLength > limit || ch.bufferedAmount > 256_000)
      return false;
    try {
      ch.send(raw);
      return true;
    } catch {
      return false;
    }
  }

  /**
   * Asks the host for a quality preset ("auto", "ultra", "high", "fast", "balanced",
   * "saver", "low", "clarity"). The host answers with the preset in force:
   * it keeps the current one for a viewer without control, and it may hold a
   * preset below its rung on a relay (see hostStats.quality_bounded).
   */
  requestQualityOverride(profile: string): void {
    this.update({ qualityOverride: profile });
    this.pendingQualityOverride = this.sendControl({
      kind: 'quality_override',
      quality_override: profile,
    })
      ? null
      : profile;
  }

  /** Asks the host to set its shared display to this mode. Resolves null on timeout or old hosts. */
  requestDisplayMatch(mode: DisplayMatchRequest): Promise<DisplayMatchResult | null> {
    return this.awaitDisplayMatchResult({ kind: 'display_match', display_match: mode });
  }

  /** Asks the host to restore the display mode it had before "Match my screen". */
  requestDisplayRestore(): Promise<DisplayMatchResult | null> {
    return this.awaitDisplayMatchResult({ kind: 'display_restore' });
  }

  private awaitDisplayMatchResult(msg: ControlMessage): Promise<DisplayMatchResult | null> {
    this.displayMatchWaiter?.(null);
    this.displayMatchWaiter = null;
    return new Promise((resolve) => {
      const done = (result: DisplayMatchResult | null) => {
        window.clearTimeout(timer);
        if (this.displayMatchWaiter === done) this.displayMatchWaiter = null;
        resolve(result);
      };
      const timer = window.setTimeout(() => done(null), 20_000);
      this.displayMatchWaiter = done;
      if (!this.sendControl(msg)) done(null);
    });
  }

  /**
   * Asks the host for the timings of the frames it sent this viewer since
   * `after`. The exchange also measures the offset between the two clocks.
   * Resolves null on timeout, which is what a host without the measurement does.
   */
  requestLatencyProbe(after: number): Promise<LatencyProbeReply | null> {
    return new Promise((resolve) => {
      const sentMs = performance.now();
      const done = (reply: LatencyProbeReply | null) => {
        window.clearTimeout(timer);
        if (this.latencyWaiters.get(sentMs) === done) this.latencyWaiters.delete(sentMs);
        resolve(reply);
      };
      const timer = window.setTimeout(() => done(null), 3000);
      this.latencyWaiters.get(sentMs)?.(null);
      this.latencyWaiters.set(sentMs, done);
      const sent = this.sendControl({
        kind: 'latency_request',
        latency: { client_sent_ms: sentMs, after },
      });
      if (!sent) done(null);
    });
  }

  /**
   * Asks the host for zero playout delay on the shared screen when this
   * browser renders it safely. A message of its own: an older host rejects
   * unknown fields, and would drop anything sent with it.
   */
  private reportPlayoutPreference(): void {
    const ua = typeof navigator !== 'undefined' ? navigator.userAgent : '';
    if (!prefersZeroPlayoutDelay(ua)) return;
    this.sendControl({ kind: 'stream_prefs', stream_prefs: { low_latency_playout: true } });
  }

  /** Reports this display's refresh bucket to the host, measuring it first if needed. */
  private reportViewerRefresh(): void {
    const send = (hz: number) =>
      this.sendControl({ kind: 'stream_prefs', stream_prefs: { viewer_refresh_hz: hz } });
    const known = measuredViewerRefresh();
    if (known) {
      send(known);
      return;
    }
    void measureViewerRefreshOnce().then((hz) => {
      if (hz) send(hz);
    });
  }

  /**
   * Resolves once the first negotiation has finished, so a track added now
   * renegotiates a settled connection. The controls show as soon as the
   * session opens; a press that lands while the connection is still being
   * set up waits for it instead of being dropped. False if it never settles.
   */
  private async waitForPeer(timeoutMs = 15_000): Promise<boolean> {
    const ready = () =>
      this.pc !== null && this.remoteDescSet && this.pc.signalingState === 'stable';
    const deadline = Date.now() + timeoutMs;
    while (!ready()) {
      if (this.disposed || Date.now() >= deadline) return false;
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
    return true;
  }

  /**
   * Toggles the local Meet microphone on/off. On first enable it captures mic
   * audio via getUserMedia and performs glare-safe in-place WebRTC renegotiation
   * so HostMiniSFU forwards audio to all other room participants immediately.
   */
  async toggleMeetMic(): Promise<void> {
    if (!(await this.waitForPeer()) || !this.pc) {
      this.updateMeetLocal({ error: 'Connect to the room before enabling microphone.' });
      return;
    }
    if (!navigator.mediaDevices?.getUserMedia) {
      this.updateMeetLocal({ error: 'Microphone requires HTTPS or localhost.' });
      return;
    }

    const existingTrack = this.localMeetStream?.getAudioTracks()[0] ?? null;
    if (existingTrack && existingTrack.readyState === 'live') {
      const nextOn = !this.meetLocal.micOn;
      existingTrack.enabled = nextOn;
      this.updateMeetLocal({ micOn: nextOn, error: null });
      this.sendMediaState(nextOn, this.meetLocal.camOn);
      return;
    }

    await this.enableMeetMicInternal();
  }

  /**
   * Sets Meet microphone transmission state explicitly for Push-to-Talk (PTT).
   * Uses instant track.enabled toggling when already captured (0ms wake lag,
   * zero WebRTC renegotiation, AI noise suppressor stays warm).
   */
  async setMeetMicTransmitting(transmitting: boolean): Promise<void> {
    if (!this.pc) return;
    const existingTrack = this.localMeetStream?.getAudioTracks()[0] ?? null;
    if (existingTrack && existingTrack.readyState === 'live') {
      if (existingTrack.enabled === transmitting && this.meetLocal.micOn === transmitting) {
        return;
      }
      existingTrack.enabled = transmitting;
      this.updateMeetLocal({ micOn: transmitting, error: null });
      this.sendMediaState(transmitting, this.meetLocal.camOn);
      return;
    }
    if (!transmitting) {
      if (this.meetLocal.micOn) {
        this.updateMeetLocal({ micOn: false });
        this.sendMediaState(false, this.meetLocal.camOn);
      }
      return;
    }
    await this.enableMeetMicInternal();
  }

  private async enableMeetMicInternal(): Promise<void> {
    if (!this.pc) return;
    if (!navigator.mediaDevices?.getUserMedia) {
      this.updateMeetLocal({ error: 'Microphone requires HTTPS or localhost.' });
      return;
    }
    try {
      const track = await this.captureMicTrack();
      if (!this.localMeetStream) {
        this.localMeetStream = new MediaStream();
      }
      this.localMeetStream.addTrack(track);
      track.onended = () => {
        this.updateMeetLocal({ micOn: false });
        this.sendMediaState(false, this.meetLocal.camOn);
      };

      if (this.localMicSender) {
        await this.localMicSender.replaceTrack(track);
      } else {
        if (typeof this.pc.addTransceiver === 'function') {
          try {
            const tr = this.pc.addTransceiver(track, {
              direction: 'sendonly',
              streams: [this.localMeetStream],
            });
            this.localMicSender = tr.sender;
          } catch {
            this.localMicSender = this.pc.addTrack(track, this.localMeetStream);
          }
        } else {
          this.localMicSender = this.pc.addTrack(track, this.localMeetStream);
        }
        await this.renegotiateLocalOffer();
      }
      this.updateMeetLocal({
        joined: true,
        micOn: true,
        localStream: this.localMeetStream,
        error: null,
      });
      this.sendMediaState(true, this.meetLocal.camOn);
    } catch (err) {
      this.updateMeetLocal({
        error: err instanceof Error ? err.message : 'Unable to access microphone',
      });
    }
  }

  /**
   * Toggles the local Meet camera on/off. Disabling stops the hardware camera
   * track immediately (turning off the webcam LED), notifies peers via media_state
   * so remote tiles drop immediately with zero frozen frame, and renegotiates cleanly.
   */
  async toggleMeetCam(): Promise<void> {
    if (!(await this.waitForPeer()) || !this.pc) {
      this.updateMeetLocal({ error: 'Connect to the room before enabling camera.' });
      return;
    }
    if (!navigator.mediaDevices?.getUserMedia) {
      this.updateMeetLocal({ error: 'Camera requires HTTPS or localhost.' });
      return;
    }

    if (this.meetLocal.camOn) {
      // Broadcast camOn=false IMMEDIATELY so remote peers unmount the video frame
      // and tear down the SFU track in <20ms with zero frozen last frame.
      this.sendMediaState(this.meetLocal.micOn, false);
      const vidTracks = this.localMeetStream?.getVideoTracks() ?? [];
      for (const t of vidTracks) {
        t.onended = null;
        t.stop();
        this.localMeetStream?.removeTrack(t);
      }
      if (this.localCamSender && this.pc) {
        try {
          this.pc.removeTrack(this.localCamSender);
        } catch {
          // ignore if already removed
        }
        this.localCamSender = null;
        await this.renegotiateLocalOffer();
      }
      this.updateMeetLocal({
        camOn: false,
        joined: this.meetLocal.micOn,
        localStream:
          this.localMeetStream && this.localMeetStream.getTracks().length > 0
            ? new MediaStream(this.localMeetStream.getTracks())
            : null,
        error: null,
      });
      return;
    }

    try {
      const track = await this.captureCamTrack();
      if (!this.localMeetStream) {
        this.localMeetStream = new MediaStream();
      }
      this.localMeetStream.addTrack(track);
      track.onended = () => {
        this.updateMeetLocal({ camOn: false });
        this.sendMediaState(this.meetLocal.micOn, false);
      };

      const ua = typeof navigator !== 'undefined' ? navigator.userAgent : '';
      const useSimulcast = !isWebKitBrowser(ua);
      const simLayers = cameraSimulcastEncodings(
        track.getSettings?.() ?? {},
        linkCondition(this.snap.hostStats),
        this.meetRemoteCount(),
      );
      if (typeof this.pc.addTransceiver === 'function') {
        try {
          const init: RTCRtpTransceiverInit = {
            direction: 'sendonly',
            streams: [this.localMeetStream],
            ...(useSimulcast
              ? {
                  sendEncodings: simLayers.map((layer) => ({
                    rid: layer.rid,
                    active: layer.active,
                    maxBitrate: layer.maxBitrate,
                    maxFramerate: layer.maxFramerate,
                    scaleResolutionDownBy: layer.scaleResolutionDownBy,
                  })),
                }
              : {}),
          };
          const transceiver = this.pc.addTransceiver(track, init);
          this.localCamSender = transceiver.sender;
        } catch {
          this.localCamSender = this.pc.addTrack(track, this.localMeetStream);
        }
      } else {
        this.localCamSender = this.pc.addTrack(track, this.localMeetStream);
      }
      this.cameraSimulcast = null;
      await this.configureCameraSender(this.pc, this.localCamSender);
      await this.renegotiateLocalOffer();
      this.updateMeetLocal({
        joined: true,
        camOn: true,
        localStream: new MediaStream(this.localMeetStream.getTracks()),
        error: null,
      });
      this.sendMediaState(this.meetLocal.micOn, true);
    } catch (err) {
      this.updateMeetLocal({
        error: err instanceof Error ? err.message : 'Unable to access camera',
      });
    }
  }

  /**
   * Captures the preferred camera (falling back gracefully to the OS default
   * if the saved hardware device was unplugged).
   */
  private async captureCamTrack(explicitDeviceId?: string): Promise<MediaStreamTrack> {
    const deviceId = (explicitDeviceId ?? loadPreferredDevices().camDeviceId).trim();
    // Ask for the camera's own best mode (up to 1080p30) instead of 360p; a
    // device that cannot start there steps down on its own.
    let captured: MediaStream;
    try {
      captured = await captureCameraWithFallback(
        (constraints) => navigator.mediaDevices.getUserMedia(constraints),
        deviceId || undefined,
      );
    } catch (err) {
      const name = (err as { name?: string } | null)?.name;
      if (name === 'NotAllowedError' || name === 'SecurityError') throw err;
      throw new Error('Unable to access camera');
    }
    const track = captured.getVideoTracks()[0];
    if (!track) {
      throw new Error('Camera returned no video track');
    }
    if ('contentHint' in track) {
      track.contentHint = 'motion';
    }
    return track;
  }

  /**
   * Captures the microphone, routing it through the in-browser AI noise
   * suppressor when one is enabled and supported. Any pipeline failure falls
   * back to a plain capture so a WASM/AudioWorklet problem can never stop a
   * call from starting.
   */
  private async captureMicTrack(explicitDeviceId?: string): Promise<MediaStreamTrack> {
    const mode = loadNoiseSuppressionMode();
    const deviceId = (explicitDeviceId ?? loadPreferredDevices().micDeviceId).trim();

    if (mode !== 'off' && isNoiseSuppressionSupported()) {
      let pipeline: MicNoiseSuppressionPipeline | null = null;
      try {
        const created = new MicNoiseSuppressionPipeline({
          onOverload: () => {
            if (this.micPipeline !== created) return;
            // Auto-fallback to Balanced (RNNoise) on CPU overload without dropping the call.
            saveNoiseSuppressionMode('rnnoise');
            void created.setMode('rnnoise').then(() => {
              if (this.micPipeline !== created) return;
              this.updateMeetLocal({
                error: 'CPU load high for Ultra — switched automatically to Balanced (RNNoise).',
              });
            });
          },
        });
        pipeline = created;
        const track = await created.start({ mode, deviceId: deviceId || undefined });
        this.micPipeline = created;
        const actual = created.getMode();
        if (actual !== mode) {
          saveNoiseSuppressionMode(actual);
        }
        return track;
      } catch {
        await pipeline?.dispose().catch(() => {});
        this.micPipeline = null;
      }
    }

    const baseAudio: MediaTrackConstraints = {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
    };
    let captured: MediaStream;
    try {
      captured = await navigator.mediaDevices.getUserMedia({
        audio: deviceId ? { ...baseAudio, deviceId: { exact: deviceId } } : baseAudio,
        video: false,
      });
    } catch {
      if (!deviceId) throw new Error('Unable to access microphone');
      captured = await navigator.mediaDevices.getUserMedia({
        audio: baseAudio,
        video: false,
      });
    }
    const track = captured.getAudioTracks()[0];
    if (!track) {
      throw new Error('Microphone returned no audio track');
    }
    return track;
  }

  /**
   * Switches the active Meet microphone hardware device live without dropping
   * the call or triggering WebRTC renegotiation (`replaceTrack`).
   */
  async setMicDevice(deviceId: string): Promise<void> {
    savePreferredDevice('mic', deviceId);
    if (!this.meetLocal.micOn || !this.localMicSender) {
      return;
    }
    const oldPipeline = this.micPipeline;
    try {
      this.micPipeline = null;
      const oldTracks = this.localMeetStream?.getAudioTracks() ?? [];

      const nextTrack = await this.captureMicTrack(deviceId);
      await this.localMicSender.replaceTrack(nextTrack);

      for (const t of oldTracks) {
        t.onended = null;
        t.stop();
        this.localMeetStream?.removeTrack(t);
      }
      await oldPipeline?.dispose().catch(() => {});

      if (!this.localMeetStream) {
        this.localMeetStream = new MediaStream();
      }
      this.localMeetStream.addTrack(nextTrack);
      nextTrack.onended = () => {
        this.updateMeetLocal({ micOn: false });
      };
      this.updateMeetLocal({
        localStream: new MediaStream(this.localMeetStream.getTracks()),
        error: null,
      });
    } catch (err) {
      if (!this.micPipeline) {
        this.micPipeline = oldPipeline;
      }
      this.updateMeetLocal({
        error: err instanceof Error ? err.message : 'Unable to switch microphone',
      });
    }
  }

  /**
   * Switches the active Meet camera hardware device live without renegotiation
   * and immediately stops the previous camera track so the hardware LED turns off.
   */
  async setCamDevice(deviceId: string): Promise<void> {
    savePreferredDevice('cam', deviceId);
    if (!this.meetLocal.camOn || !this.localCamSender) {
      return;
    }
    try {
      const oldTracks = this.localMeetStream?.getVideoTracks() ?? [];
      const nextTrack = await this.captureCamTrack(deviceId);
      await this.localCamSender.replaceTrack(nextTrack);
      // The new camera may capture at a different size.
      await this.applyCameraSendPlan(this.localCamSender, true);

      for (const t of oldTracks) {
        t.onended = null;
        t.stop();
        this.localMeetStream?.removeTrack(t);
      }

      if (!this.localMeetStream) {
        this.localMeetStream = new MediaStream();
      }
      this.localMeetStream.addTrack(nextTrack);
      nextTrack.onended = () => {
        this.updateMeetLocal({ camOn: false });
      };
      this.updateMeetLocal({
        localStream: new MediaStream(this.localMeetStream.getTracks()),
        error: null,
      });
    } catch (err) {
      this.updateMeetLocal({
        error: err instanceof Error ? err.message : 'Unable to switch camera',
      });
    }
  }

  /** The noise-suppression mode the next mic capture will use. */
  getNoiseSuppressionMode(): NoiseSuppressionMode {
    return this.micPipeline?.getMode() ?? loadNoiseSuppressionMode();
  }

  /** Whether the live mic pipeline can still switch modes in place. */
  isNoiseSuppressionActive(): boolean {
    return this.micPipeline !== null;
  }

  /**
   * Persists the mode and, when a call is live, rebuilds the audio graph in
   * place — the outgoing track is unchanged, so no renegotiation is needed.
   */
  async setNoiseSuppressionMode(mode: NoiseSuppressionMode): Promise<NoiseSuppressionMode> {
    saveNoiseSuppressionMode(mode);
    if (!this.micPipeline) {
      return mode;
    }
    try {
      const actual = await this.micPipeline.setMode(mode);
      if (actual !== mode) {
        saveNoiseSuppressionMode(actual);
      }
      return actual;
    } catch {
      return this.micPipeline.getMode();
    }
  }

  /**
   * Stops local Meet microphone and camera tracks and removes their RTP senders.
   */
  async leaveMeetMedia(): Promise<void> {
    let removed = false;
    if (this.micPipeline) {
      await this.micPipeline.dispose().catch(() => {});
      this.micPipeline = null;
    }
    if (this.localMeetStream) {
      for (const t of this.localMeetStream.getTracks()) {
        t.onended = null;
        t.stop();
      }
      this.localMeetStream = null;
    }
    if (this.pc) {
      if (this.localMicSender) {
        try {
          this.pc.removeTrack(this.localMicSender);
          removed = true;
        } catch {
          // ignore
        }
        this.localMicSender = null;
      }
      if (this.localCamSender) {
        try {
          this.pc.removeTrack(this.localCamSender);
          removed = true;
        } catch {
          // ignore
        }
        this.localCamSender = null;
      }
    }
    this.updateMeetLocal({ ...INITIAL_MEET_LOCAL });
    this.sendMediaState(false, false);
    if (removed) {
      await this.renegotiateLocalOffer();
    }
  }

  disconnect(): void {
    this.disposed = true;
    this.clearPeerRebuild();
    if (this.statsTimer !== null) {
      window.clearInterval(this.statsTimer);
      this.statsTimer = null;
    }
    this.offerStarted = false;
    this.remoteDescSet = false;
    this.pendingICE = [];
    this.pendingMove = null;
    this.pendingLocalTracks = null;

    if (this.micPipeline) {
      void this.micPipeline.dispose().catch(() => {});
      this.micPipeline = null;
    }
    if (this.localMeetStream) {
      for (const t of this.localMeetStream.getTracks()) {
        t.onended = null;
        t.stop();
      }
      this.localMeetStream = null;
    }
    this.localMicSender = null;
    this.localCamSender = null;
    this.peerScreenStreams.clear();
    this.meetStreams.clear();
    this.emitMeetStreams();
    this.updateMeetLocal({ ...INITIAL_MEET_LOCAL });

    this.closeTransport();

    if (this.socket) {
      this.socket.close();
      this.socket = null;
    }

    this.update({
      wsState: 'closed',
      inputGranted: false,
      lastControlNotice: null,
      connectionState: 'idle',
      iceState: 'new',
      openChannels: [],
      localRttMs: null,
    });
  }

  /** Closes the PeerConnection and DataChannels without touching signaling or Meet state. */
  private closeTransport(): void {
    this.abortActiveFileDataTransfers();
    for (const ch of this.channels.values()) {
      try {
        ch.close();
      } catch {
        // ignore close errors
      }
    }
    this.channels.clear();

    if (this.pc) {
      this.pc.onconnectionstatechange = null;
      this.pc.oniceconnectionstatechange = null;
      this.pc.ontrack = null;
      this.pc.ondatachannel = null;
      this.pc.onicecandidate = null;
      this.pc.close();
      this.pc = null;
    }
    this.remoteStream = null;
    this.localMicSender = null;
    this.localCamSender = null;
  }

  /**
   * Schedules a bounded rebuild of the PeerConnection. Only one rebuild is ever
   * pending, and the whole episode is capped so a host that never comes back
   * stops costing battery.
   */
  private schedulePeerRebuild(delayMs: number): void {
    if (this.disposed || this.rebuildTimer !== null) return;
    const now = Date.now();
    if (this.rebuildEpisodeStartedAt === null) {
      this.rebuildEpisodeStartedAt = now;
    }
    if (now - this.rebuildEpisodeStartedAt >= PEER_REBUILD_WINDOW_MS) {
      this.update({ error: 'Remote desktop connection was lost.' });
      return;
    }
    const delay = Math.max(
      delayMs,
      Math.min(PEER_REBUILD_BASE_MS * 2 ** this.rebuildAttempts, PEER_REBUILD_MAX_MS),
    );
    this.rebuildAttempts += 1;
    this.rebuildTimer = window.setTimeout(() => {
      this.rebuildTimer = null;
      void this.rebuildPeerConnection();
    }, delay);
  }

  private clearPeerRebuild(): void {
    if (this.rebuildTimer !== null) {
      window.clearTimeout(this.rebuildTimer);
      this.rebuildTimer = null;
    }
    this.rebuildAttempts = 0;
    this.rebuildEpisodeStartedAt = null;
  }

  private resetPeerRebuild(): void {
    this.clearPeerRebuild();
  }

  private async rebuildPeerConnection(): Promise<void> {
    if (this.disposed) return;
    if (this.pc?.connectionState === 'connected') return;

    // Preserve local Meet tracks so a transport rebuild never silently drops
    // the user out of an active voice/video call.
    const micTrack = this.localMeetStream?.getAudioTracks()[0] ?? null;
    const camTrack = this.localMeetStream?.getVideoTracks()[0] ?? null;

    this.closeTransport();
    this.offerStarted = false;
    this.remoteDescSet = false;
    this.pendingICE = [];
    this.pendingMove = null;
    this.peerScreenStreams.clear();
    this.meetStreams.clear();
    this.emitMeetStreams();
    this.update({
      connectionState: 'idle',
      iceState: 'new',
      openChannels: [],
      inputGranted: false,
    });

    if (this.snap.wsState !== 'connected') {
      // Signaling is still down; its reconnect handler drives a fresh negotiation.
      return;
    }
    this.pendingLocalTracks = { mic: micTrack, cam: camTrack };
    try {
      await this.startPeerNegotiation();
    } finally {
      this.pendingLocalTracks = null;
    }
  }

  private async startPeerNegotiation(): Promise<void> {
    this.offerStarted = true;
    try {
      const iceServers = await resolveICEServers(
        this.opts.roomId,
        this.opts.token,
        this.opts.participantId,
      );
      const pc = new RTCPeerConnection({ iceServers });
      this.pc = pc;
      this.remoteDescSet = false;
      this.pendingICE = [];

      // Request host screen video + audio tracks (recvonly) unless running Meet-only.
      if (this.opts.recvScreen !== false) {
        const videoTransceiver = pc.addTransceiver('video', { direction: 'recvonly' });
        if (
          typeof videoTransceiver.setCodecPreferences === 'function' &&
          typeof RTCRtpReceiver !== 'undefined' &&
          typeof RTCRtpReceiver.getCapabilities === 'function'
        ) {
          try {
            const caps = RTCRtpReceiver.getCapabilities('video');
            if (caps?.codecs?.length) {
              const prefs = loadRemoteControlPrefs();
              videoTransceiver.setCodecPreferences(rankReceiveVideoCodecs(caps.codecs, prefs));
            }
          } catch {
            // Browser rejected custom codec preference list; continue with defaults.
          }
        }
        pc.addTransceiver('audio', { direction: 'recvonly' });
      }

      // A transport rebuild re-publishes the caller's existing Meet tracks so the
      // rebuild is invisible to everyone already in the call.
      const reattach = this.pendingLocalTracks;
      if (reattach && this.localMeetStream) {
        if (reattach.mic) {
          this.localMicSender =
            typeof pc.addTransceiver === 'function'
              ? pc.addTransceiver(reattach.mic, {
                  direction: 'sendonly',
                  streams: [this.localMeetStream],
                }).sender
              : pc.addTrack(reattach.mic, this.localMeetStream);
        }
        if (reattach.cam) {
          this.localCamSender =
            typeof pc.addTransceiver === 'function'
              ? pc.addTransceiver(reattach.cam, {
                  direction: 'sendonly',
                  streams: [this.localMeetStream],
                }).sender
              : pc.addTrack(reattach.cam, this.localMeetStream);
          await this.configureCameraSender(pc, this.localCamSender);
        }
      }

      pc.ontrack = (event) => {
        const streamId = event.streams[0]?.id ?? '';
        const screenPeerId = parseScreenStreamPeerId(streamId);
        if (screenPeerId) {
          if (event.track.kind === 'video' && event.receiver) {
            // Chromium shows screen frames as soon as they decode. WebKit keeps a
            // small floor: at 0 ms it discards multi-packet H.264 frames.
            const rx = event.receiver as RTCRtpReceiver & {
              playoutDelayHint?: number;
              jitterBufferTarget?: number;
            };
            const hintSec = screenPlayoutDelaySec(
              typeof navigator !== 'undefined' ? navigator.userAgent : '',
            );
            try {
              if ('playoutDelayHint' in rx) rx.playoutDelayHint = hintSec;
              if ('jitterBufferTarget' in rx) rx.jitterBufferTarget = Math.round(hintSec * 1000);
            } catch {
              // Ignore browser-specific receiver hint restrictions.
            }
          }
          const prevStream = this.peerScreenStreams.get(screenPeerId);
          const keptTracks = (prevStream?.getTracks() ?? []).filter(
            (t) => t.kind !== event.track.kind && t.readyState === 'live',
          );
          const screenStream = new MediaStream([...keptTracks, event.track]);
          this.peerScreenStreams.set(screenPeerId, screenStream);
          const cleanupScreenTrack = () => {
            const current = this.peerScreenStreams.get(screenPeerId);
            if (!current) return;
            const remaining = current
              .getTracks()
              .filter((t) => t !== event.track && t.readyState === 'live');
            if (remaining.length === 0) {
              this.peerScreenStreams.delete(screenPeerId);
              this.opts.onPeerScreenStream?.(screenPeerId, null);
            } else {
              const updated = new MediaStream(remaining);
              this.peerScreenStreams.set(screenPeerId, updated);
              this.opts.onPeerScreenStream?.(screenPeerId, updated);
            }
          };
          event.track.onended = cleanupScreenTrack;
          this.opts.onPeerScreenStream?.(screenPeerId, screenStream);
          return;
        }

        const meetPeerId = parseMeetStreamPeerId(streamId);
        if (meetPeerId) {
          if (event.track.kind === 'video' && event.receiver) {
            const rx = event.receiver as RTCRtpReceiver & {
              playoutDelayHint?: number;
              jitterBufferTarget?: number;
            };
            const hintSec = recommendedPlayoutDelaySec(
              typeof navigator !== 'undefined' ? navigator.userAgent : '',
            );
            try {
              if ('playoutDelayHint' in rx) rx.playoutDelayHint = hintSec;
              if ('jitterBufferTarget' in rx) rx.jitterBufferTarget = Math.round(hintSec * 1000);
            } catch {
              // Ignore browser-specific receiver hint restrictions.
            }
          }
          const prevStream = this.meetStreams.get(meetPeerId);
          // Replace any stale ended/muted track of the same kind on re-enable
          // and allocate a fresh MediaStream reference so React <audio>/<video>
          // elements re-bind and resume playback cleanly (critical on WKWebView/Safari).
          const keptTracks = (prevStream?.getTracks() ?? []).filter(
            (existing) => existing.kind !== event.track.kind && existing.readyState === 'live',
          );
          const peerStream = new MediaStream([...keptTracks, event.track]);
          this.meetStreams.set(meetPeerId, peerStream);
          const cleanupTrack = () => {
            const current = this.meetStreams.get(meetPeerId);
            if (!current) return;
            const remaining = current
              .getTracks()
              .filter((t) => t !== event.track && t.readyState === 'live');
            if (remaining.length === 0) {
              this.meetStreams.delete(meetPeerId);
            } else {
              this.meetStreams.set(meetPeerId, new MediaStream(remaining));
            }
            this.emitMeetStreams();
          };
          event.track.onended = cleanupTrack;
          event.track.onmute = () => this.emitMeetStreams();
          event.track.onunmute = () => this.emitMeetStreams();
          this.emitMeetStreams();
          return;
        }

        if (event.track.kind === 'video' && event.receiver) {
          // Chromium shows screen frames as soon as they decode. WebKit keeps a
          // small floor: at 0 ms it discards multi-packet H.264 frames.
          const rx = event.receiver as RTCRtpReceiver & {
            playoutDelayHint?: number;
            jitterBufferTarget?: number;
          };
          const hintSec = screenPlayoutDelaySec(
            typeof navigator !== 'undefined' ? navigator.userAgent : '',
          );
          try {
            if ('playoutDelayHint' in rx) rx.playoutDelayHint = hintSec;
            if ('jitterBufferTarget' in rx) rx.jitterBufferTarget = Math.round(hintSec * 1000);
          } catch {
            // Ignore browser-specific receiver hint restrictions.
          }
        }
        if (!this.remoteStream) {
          this.remoteStream = event.streams[0] ?? new MediaStream();
        }
        if (!this.remoteStream.getTracks().includes(event.track)) {
          this.remoteStream.addTrack(event.track);
        }
        this.opts.onRemoteStream?.(this.remoteStream);
      };

      pc.onicecandidate = (event) => {
        if (!event.candidate || !this.socket) return;
        this.socket.send({
          version: PROTOCOL_VERSION,
          type: 'ice_candidate',
          room_id: this.opts.roomId,
          sender_id: this.opts.participantId,
          target_id: 'p_host',
          sent_at: new Date().toISOString(),
          payload: event.candidate.toJSON(),
        });
      };

      pc.onconnectionstatechange = () => {
        if (pc.connectionState === 'connected') {
          this.update({ connectionState: pc.connectionState, error: null });
          this.startStatsPolling();
          this.resetPeerRebuild();
          return;
        }
        if (pc.connectionState === 'failed') {
          this.update({
            connectionState: pc.connectionState,
            error:
              'Voice, camera, and screen-share could not connect directly (NAT/firewall blocked UDP) — retrying. Make sure the host is running the updated TailConnect build with Public Funnel TURN relay active.',
          });
          this.schedulePeerRebuild(PEER_REBUILD_BASE_MS);
          return;
        }
        this.update({ connectionState: pc.connectionState });
        if (pc.connectionState === 'disconnected') {
          // 'disconnected' is often a transient Wi-Fi/tunnel blip that ICE heals
          // on its own, so give it a grace period before tearing the transport down.
          this.schedulePeerRebuild(PEER_DISCONNECTED_GRACE_MS);
        }
      };

      pc.oniceconnectionstatechange = () => {
        if (pc.iceConnectionState === 'failed') {
          this.update({
            iceState: pc.iceConnectionState,
            error:
              'Voice, camera, and screen-share could not traverse NAT — retrying. Make sure the host is running the updated TailConnect build with Public Funnel TURN relay active.',
          });
          return;
        }
        this.update({ iceState: pc.iceConnectionState });
      };

      // Open the canonical SCTP DataChannels (control, input, clipboard, chat, files, filedata).
      for (const label of DATA_CHANNEL_LABELS) {
        const init: RTCDataChannelInit =
          label === 'input' ? { ordered: false, maxRetransmits: 0 } : { ordered: true };
        const dc = pc.createDataChannel(label, init);
        if (label === 'filedata') {
          dc.binaryType = 'arraybuffer';
          dc.bufferedAmountLowThreshold = FILE_DATA_LOW_WATER_BYTES;
          dc.onbufferedamountlow = () => {
            this.wakeFileDataWaiters();
          };
        }
        this.channels.set(label, dc);

        if (label === 'input') {
          // Wake the sender as soon as the unordered queue drains below the low
          // water mark so a coalesced pointer move is never stranded.
          dc.bufferedAmountLowThreshold = INPUT_LOW_WATER_BYTES;
          dc.onbufferedamountlow = () => {
            if (dc.readyState !== 'open' || dc.bufferedAmount >= INPUT_BACKPRESSURE_BYTES) return;
            this.flushPendingMove();
          };
        }

        dc.onopen = () => {
          this.syncOpenChannels();
          if (label === 'control') {
            this.sendControl({ kind: 'quality_request' });
            this.sendStreamPreferences(loadRemoteControlPrefs());
            this.reportViewerRefresh();
            this.reportPlayoutPreference();
            if (this.pendingQualityOverride)
              this.requestQualityOverride(this.pendingQualityOverride);
            this.sendMediaState(this.meetLocal.micOn, this.meetLocal.camOn);
          }
        };
        dc.onclose = () => {
          if (label === 'filedata' && this.channels.get(label) === dc) {
            this.abortActiveFileDataTransfers();
          }
          this.syncOpenChannels();
        };
        dc.onmessage = (event) => {
          if (this.channels.get(label) !== dc) return;
          if (label === 'filedata') {
            this.handleFileDataMessage(event.data);
            return;
          }
          const text = decodeDataChannelText(event.data);
          if (text === null) return;
          if (label === 'input') {
            try {
              const msg = JSON.parse(text) as ControlMessage;
              if (msg.kind === 'peer_input' && msg.sender_id && msg.input) {
                this.opts.onPeerInput?.(msg.sender_id, msg.input, msg.sender_name);
              }
            } catch {
              // ignore malformed peer input payload
            }
          } else if (label === 'control') {
            this.handleControlMessage(text);
          } else if (label === 'chat') {
            try {
              const msg = JSON.parse(text) as ChatMessage;
              this.opts.onChatMessage?.(msg);
            } catch {
              // ignore malformed chat payload
            }
          } else if (label === 'clipboard') {
            try {
              const ev = JSON.parse(text) as ClipboardEvent;
              this.opts.onClipboardEvent?.(ev);
            } catch {
              // ignore malformed clipboard payload
            }
          } else if (label === 'files') {
            try {
              const tr = JSON.parse(text) as TransferRecord;
              if (tr?.id) {
                this.opts.onFileTransfer?.(tr);
              }
            } catch {
              // ignore malformed transfer payload
            }
          }
        };
      }

      const offer = await pc.createOffer();
      const upgradedSdp = offer.sdp ? upgradeOfferVideoLevels(offer.sdp) : offer.sdp;
      let finalOffer: RTCSessionDescriptionInit = offer;
      if (upgradedSdp && upgradedSdp !== offer.sdp) {
        try {
          await pc.setLocalDescription({ type: offer.type, sdp: upgradedSdp });
          finalOffer = { type: offer.type, sdp: upgradedSdp };
        } catch {
          await pc.setLocalDescription(offer);
        }
      } else {
        await pc.setLocalDescription(offer);
      }

      this.socket?.send({
        version: PROTOCOL_VERSION,
        type: 'sdp_offer',
        room_id: this.opts.roomId,
        sender_id: this.opts.participantId,
        target_id: 'p_host',
        sent_at: new Date().toISOString(),
        payload: { sdp: finalOffer.sdp },
      });
    } catch (err) {
      this.offerStarted = false;
      this.update({
        error: err instanceof Error ? err.message : 'WebRTC negotiation failed',
      });
    }
  }

  private async handleSignal(env: SignalEnvelope): Promise<void> {
    switch (env.type) {
      case 'sdp_offer': {
        const payload = env.payload as SDPPayload | undefined;
        if (!payload?.sdp) return;
        const sdp = payload.sdp;
        this.sigChain = this.sigChain
          .then(async () => {
            if (!this.pc) return;
            // Polite peer rollback if a local renegotiation collided with host offer.
            if (this.pc.signalingState !== 'stable') {
              await this.pc.setLocalDescription({ type: 'rollback' });
            }
            await this.pc.setRemoteDescription({ type: 'offer', sdp });
            this.remoteDescSet = true;
            for (const cand of this.pendingICE) {
              await this.pc.addIceCandidate(cand);
            }
            this.pendingICE = [];
            const answer = await this.pc.createAnswer();
            const upgradedAnswerSdp = answer.sdp ? upgradeOfferVideoLevels(answer.sdp) : answer.sdp;
            let finalAnswer: RTCSessionDescriptionInit = answer;
            if (upgradedAnswerSdp && upgradedAnswerSdp !== answer.sdp) {
              try {
                await this.pc.setLocalDescription({ type: answer.type, sdp: upgradedAnswerSdp });
                finalAnswer = { type: answer.type, sdp: upgradedAnswerSdp };
              } catch {
                await this.pc.setLocalDescription(answer);
              }
            } else {
              await this.pc.setLocalDescription(answer);
            }
            this.socket?.send({
              version: PROTOCOL_VERSION,
              type: 'sdp_answer',
              room_id: this.opts.roomId,
              sender_id: this.opts.participantId,
              target_id: 'p_host',
              sent_at: new Date().toISOString(),
              payload: { sdp: finalAnswer.sdp },
            });
          })
          .catch((err) => {
            this.update({
              error: err instanceof Error ? err.message : 'Meet renegotiation failed',
            });
          });
        return;
      }

      case 'sdp_answer': {
        const payload = env.payload as SDPPayload | undefined;
        if (!payload?.sdp) return;
        const sdp = payload.sdp;
        this.sigChain = this.sigChain
          .then(async () => {
            if (this.pc?.signalingState !== 'have-local-offer') return;
            await this.pc.setRemoteDescription({ type: 'answer', sdp });
            this.remoteDescSet = true;
            for (const cand of this.pendingICE) {
              await this.pc.addIceCandidate(cand);
            }
            this.pendingICE = [];
          })
          .catch(() => {
            // ignore stale answer after rollback
          });
        return;
      }

      case 'ice_candidate': {
        const cand = env.payload as RTCIceCandidateInit | undefined;
        if (!this.pc || !cand?.candidate) return;
        if (!this.remoteDescSet) {
          this.pendingICE.push(cand);
          return;
        }
        await this.pc.addIceCandidate(cand);
        return;
      }

      case 'approval_update': {
        const body = env.payload as
          | {
              room_closed?: boolean;
              reason?: string;
              participant?: { approval_state?: string; input_granted?: boolean };
              room_state?: RoomShareControlState;
            }
          | undefined;
        if (body?.room_closed) {
          this.triggerRoomClosed(body.reason || 'Host ended the meeting');
          return;
        }
        const state = body?.participant?.approval_state;
        if (state) {
          this.opts.onApprovalChanged?.(state);
          if (state === 'revoked') {
            this.triggerRoomClosed(body?.reason || 'You were removed from the meeting');
            return;
          }
          if (state === 'approved' && !this.offerStarted) {
            void this.startPeerNegotiation();
          }
        }
        if (typeof body?.participant?.input_granted === 'boolean') {
          this.update({ inputGranted: body.participant.input_granted });
        }
        if (body?.room_state) {
          this.receiveRoomState(body.room_state);
        }
        return;
      }

      case 'peer_left': {
        const body = env.payload as { participant?: { id?: string } } | undefined;
        const leftId = body?.participant?.id;
        if (leftId) {
          let meetChanged = false;
          if (this.meetStreams.delete(leftId)) {
            meetChanged = true;
          }
          if (this.peerScreenStreams.delete(leftId)) {
            this.opts.onPeerScreenStream?.(leftId, null);
          }
          if (meetChanged) {
            this.emitMeetStreams();
          }
        }
        return;
      }

      case 'permission_update': {
        const body = env.payload as
          | {
              input_granted?: boolean;
              panic_cut?: boolean;
              room_state?: RoomShareControlState;
              control_requested?: boolean;
              participant_id?: string;
              display_name?: string;
              target_id?: string;
            }
          | undefined;
        if (body?.room_state) {
          this.receiveRoomState(body.room_state);
        }
        if (body?.control_requested && body.participant_id) {
          this.opts.onPeerControlRequest?.({
            senderId: body.participant_id,
            senderName: body.display_name || body.participant_id,
            targetId: body.target_id || this.opts.participantId,
          });
        }
        if (typeof body?.input_granted === 'boolean') {
          this.update({
            inputGranted: body.input_granted,
            lastControlNotice: body.panic_cut
              ? 'Host triggered Panic Cut — all remote input revoked'
              : body.input_granted
                ? 'Host granted remote input control'
                : 'Host switched session to View-Only',
          });
        }
        return;
      }

      case 'chat_message': {
        const msg = env.payload as ChatMessage | undefined;
        if (msg?.message_id) {
          this.opts.onChatMessage?.(msg);
        }
        return;
      }

      case 'transfer_update': {
        const tr = env.payload as TransferRecord | undefined;
        if (tr?.id) {
          this.opts.onFileTransfer?.(tr);
        }
        return;
      }

      case 'clipboard_event': {
        const ev = env.payload as ClipboardEvent | undefined;
        if (ev?.event_id) {
          this.opts.onClipboardEvent?.(ev);
        }
        return;
      }

      case 'annotation': {
        const ev = env.payload as AnnotationEvent | undefined;
        if (ev?.kind) {
          this.opts.onAnnotation?.(ev);
        }
        return;
      }

      case 'error': {
        const errPayload = env.payload as { error?: string; code?: string } | undefined;
        if (errPayload?.code === 'not_approved') {
          this.offerStarted = false;
          this.update({ lastControlNotice: 'Waiting for host approval...' });
        } else if (errPayload?.error) {
          this.update({ error: errPayload.error });
        }
        return;
      }
    }
  }

  private canShowLockedPointerReceipt(): boolean {
    return (
      !this.disposed &&
      !this.roomClosedFired &&
      this.snap.inputGranted &&
      this.snap.wsState === 'connected' &&
      this.snap.connectionState === 'connected' &&
      this.snap.openChannels.includes('control')
    );
  }

  private handleControlMessage(raw: string): void {
    try {
      const msg = JSON.parse(raw) as ControlMessage;
      switch (msg.kind) {
        case 'locked_pointer_moved':
          // Only the host sends this private receipt. It carries no coordinates
          // and cannot grant control or change which input events are allowed.
          if (
            !this.canShowLockedPointerReceipt() ||
            Object.keys(msg).some((key) => key !== 'kind' && key !== 'sent_at')
          )
            return;
          if (this.lockedPointerTimer !== null) window.clearTimeout(this.lockedPointerTimer);
          this.lockedPointerTimer = window.setTimeout(() => {
            this.lockedPointerTimer = null;
            this.update({ recentLockedPointerMove: false });
          }, 4000);
          if (!this.snap.recentLockedPointerMove) this.update({ recentLockedPointerMove: true });
          break;
        case 'permission_update':
          this.update({
            inputGranted: Boolean(msg.input_granted),
            lastControlNotice: msg.input_granted ? 'Remote control is active' : 'View-only mode',
          });
          break;
        case 'panic_cut':
          this.update({
            inputGranted: false,
            lastControlNotice: 'Host revoked all remote control',
          });
          break;
        case 'input_denied': {
          const stillGranted = typeof msg.input_granted === 'boolean' ? msg.input_granted : false;
          const notice =
            msg.reason === 'host_os_input_unavailable'
              ? 'Host OS input unavailable — check /dev/uinput (Linux) or Accessibility (macOS)'
              : msg.reason === 'host_local_preview'
                ? 'Local host preview does not inject input onto itself'
                : msg.reason && msg.reason !== 'view_only'
                  ? `Remote input error: ${msg.reason}`
                  : 'View-only mode — ask host to enable control';
          this.update({
            inputGranted: stillGranted,
            inputDeniedCount: this.snap.inputDeniedCount + 1,
            lastControlNotice: notice,
          });
          break;
        }
        case 'quality_stats':
          this.update({
            hostStats: msg.stats ?? null,
            // The host's report is the truth about the preset in force.
            qualityOverride: msg.stats?.quality_override || this.snap.qualityOverride,
            activeCodec: msg.stats?.active_codec || this.snap.activeCodec,
            activeHDR:
              typeof msg.stats?.active_hdr === 'boolean'
                ? msg.stats.active_hdr
                : this.snap.activeHDR,
            inputGranted:
              typeof msg.input_granted === 'boolean' ? msg.input_granted : this.snap.inputGranted,
          });
          if (this.localCamSender) void this.applyCameraSendPlan(this.localCamSender, false);
          break;
        case 'stream_prefs':
          if (msg.stream_prefs) {
            this.update({
              activeCodec: msg.stream_prefs.active_codec || this.snap.activeCodec,
              activeHDR:
                typeof msg.stream_prefs.active_hdr === 'boolean'
                  ? msg.stream_prefs.active_hdr
                  : this.snap.activeHDR,
              hostSupportsHEVC:
                typeof msg.stream_prefs.host_supports_hevc === 'boolean'
                  ? msg.stream_prefs.host_supports_hevc
                  : this.snap.hostSupportsHEVC,
              hostSupportsHDR:
                typeof msg.stream_prefs.host_supports_hdr === 'boolean'
                  ? msg.stream_prefs.host_supports_hdr
                  : this.snap.hostSupportsHDR,
              hostSupportsAV1:
                typeof msg.stream_prefs.host_supports_av1 === 'boolean'
                  ? msg.stream_prefs.host_supports_av1
                  : this.snap.hostSupportsAV1,
              hostSupportsChroma444:
                typeof msg.stream_prefs.host_supports_chroma_444 === 'boolean'
                  ? msg.stream_prefs.host_supports_chroma_444
                  : this.snap.hostSupportsChroma444,
            });
          }
          break;
        case 'quality_override':
          if (msg.quality_override) {
            this.update({ qualityOverride: msg.quality_override });
          }
          break;
        case 'annotation':
          if (msg.annotation?.kind) {
            this.opts.onAnnotation?.(msg.annotation);
          }
          break;
        case 'room_state':
          if (msg.room_state) {
            this.receiveRoomState(msg.room_state);
          }
          break;
        case 'control_request':
          if (msg.sender_id) {
            this.opts.onPeerControlRequest?.({
              senderId: msg.sender_id,
              senderName: msg.sender_name || msg.sender_id,
              targetId: msg.target_id || this.opts.participantId,
            });
          }
          break;
        case 'peer_input':
          if (msg.sender_id && msg.input) {
            this.opts.onPeerInput?.(msg.sender_id, msg.input, msg.sender_name);
          }
          break;
        case 'remote_cursor':
          if (msg.cursor?.actor_id) {
            this.opts.onRemoteCursor?.(msg.cursor);
          }
          break;
        case 'cursor_shape':
          if (msg.cursor_shape?.shape || msg.cursor_shape?.image_png) {
            this.opts.onCursorShape?.(msg.cursor_shape);
          }
          break;
        case 'cursor_visibility':
          if (typeof msg.show_cursor === 'boolean') {
            this.opts.onCursorVisibility?.(msg.show_cursor);
          }
          break;
        case 'latency_stats': {
          const receivedMs = performance.now();
          if (msg.latency) {
            this.latencyWaiters.get(msg.latency.client_sent_ms)?.({
              probe: msg.latency,
              receivedMs,
            });
          }
          break;
        }
        case 'display_match_result':
          if (msg.display_match_result && this.displayMatchWaiter) {
            this.displayMatchWaiter(msg.display_match_result);
          }
          break;
        case 'room_closed':
          this.triggerRoomClosed(msg.reason || 'Host ended the meeting');
          break;
      }
    } catch {
      // ignore malformed control message
    }
  }

  /** Requests the sharing host to show or hide its OS main cursor in the video stream. */
  setRemoteCursorVisible(show: boolean): boolean {
    return this.sendControl({ kind: 'cursor_visibility', show_cursor: show });
  }

  /** Sends viewer stream quality, codec, native-4K, and 10-bit HDR preferences to the host. */
  sendStreamPreferences(prefs: RemoteControlPrefs): boolean {
    const caps = detectViewerVideoCapabilities();
    return this.sendControl({
      kind: 'stream_prefs',
      stream_prefs: {
        native_resolution: prefs.nativeResolution,
        preferred_codec: prefs.preferredCodec,
        hdr: prefs.hdrEnabled && caps.supportsHEVCMain10,
        viewer_supports_hevc: caps.supportsHEVC,
        viewer_supports_hdr: caps.supportsHEVCMain10 && caps.supportsDisplayHDR,
        viewer_supports_av1: caps.supportsAV1,
      },
    });
  }

  private triggerRoomClosed(reason: string): void {
    if (this.roomClosedFired) return;
    this.roomClosedFired = true;
    this.update({ inputGranted: false });
    this.socket?.close();
    this.opts.onRoomClosed?.(reason);
  }

  private startStatsPolling(): void {
    if (this.statsTimer !== null) return;
    this.statsTimer = window.setInterval(() => {
      void this.pollLocalStats();
      this.sendControl({ kind: 'quality_request' });
    }, 2500);
  }

  private async pollLocalStats(): Promise<void> {
    if (!this.pc) return;
    try {
      const report = await this.pc.getStats();
      const candidates = new Map<string, { candidateType?: string }>();
      const codecsById = new Map<string, { mimeType?: string; sdpFmtpLine?: string }>();
      let rttMs: number | null = null;
      let candidateType = '';
      let relayed = false;
      let videoWidth: number | undefined;
      let videoHeight: number | undefined;
      let videoFps: number | undefined;
      let rxCodec: string | undefined;

      report.forEach((stat) => {
        if (stat.type === 'local-candidate' || stat.type === 'remote-candidate') {
          candidates.set(stat.id, { candidateType: stat.candidateType });
        } else if (stat.type === 'codec') {
          codecsById.set(stat.id, {
            mimeType: stat.mimeType,
            sdpFmtpLine: stat.sdpFmtpLine,
          });
        }
      });

      report.forEach((stat) => {
        if (stat.type === 'candidate-pair' && (stat.nominated || stat.state === 'succeeded')) {
          if (typeof stat.currentRoundTripTime === 'number') {
            rttMs = Math.round(stat.currentRoundTripTime * 1000 * 10) / 10;
          }
          const local = candidates.get(stat.localCandidateId);
          const remote = candidates.get(stat.remoteCandidateId);
          candidateType = local?.candidateType ?? remote?.candidateType ?? '';
          relayed = local?.candidateType === 'relay' || remote?.candidateType === 'relay';
        } else if (stat.type === 'inbound-rtp' && stat.kind === 'video') {
          if (typeof stat.frameWidth === 'number' && stat.frameWidth > 0) {
            videoWidth = stat.frameWidth;
          }
          if (typeof stat.frameHeight === 'number' && stat.frameHeight > 0) {
            videoHeight = stat.frameHeight;
          }
          if (typeof stat.framesPerSecond === 'number' && stat.framesPerSecond > 0) {
            videoFps = Math.round(stat.framesPerSecond);
          }
          if (typeof stat.codecId === 'string') {
            const c = codecsById.get(stat.codecId);
            const mime = (c?.mimeType || '').toLowerCase();
            if (mime.includes('h265') || mime.includes('hevc')) {
              rxCodec = (c?.sdpFmtpLine || '').toLowerCase().includes('profile-id=2')
                ? 'h265_hdr'
                : 'h265';
            } else if (mime.includes('h264')) {
              rxCodec = 'h264';
            } else if (mime.includes('vp8')) {
              rxCodec = 'vp8';
            }
          }
        }
      });

      this.update({
        localRttMs: rttMs,
        localCandidateType: candidateType,
        relayed,
        ...(videoWidth ? { videoWidth } : {}),
        ...(videoHeight ? { videoHeight } : {}),
        ...(videoFps ? { videoFps } : {}),
        ...(rxCodec ? { activeCodec: rxCodec, activeHDR: rxCodec === 'h265_hdr' } : {}),
      });
    } catch {
      // ignore transient getStats errors
    }
  }

  private syncOpenChannels(): void {
    const open: DataChannelName[] = [];
    for (const [label, ch] of this.channels.entries()) {
      if (ch.readyState === 'open') {
        open.push(label);
      }
    }
    this.update({ openChannels: open });
  }

  /**
   * Configures a Meet webcam sender for smooth, low-latency 30fps cross-OS
   * streaming between macOS WKWebView/Safari and Linux/Windows Chromium.
   */
  private async configureCameraSender(pc: RTCPeerConnection, sender: RTCRtpSender): Promise<void> {
    try {
      const transceiver = pc.getTransceivers?.().find((tr) => tr.sender === sender);
      if (
        transceiver &&
        typeof transceiver.setCodecPreferences === 'function' &&
        typeof RTCRtpSender !== 'undefined' &&
        typeof RTCRtpSender.getCapabilities === 'function'
      ) {
        const caps = RTCRtpSender.getCapabilities('video');
        if (caps?.codecs?.length) {
          transceiver.setCodecPreferences(rankMeetCameraCodecs(caps.codecs));
        }
      }
    } catch {
      // Browser rejected custom camera codec preference list; continue with defaults.
    }
    await this.applyCameraSendPlan(sender, true);
  }

  private receiveRoomState(state: RoomShareControlState) {
    // Silent viewers receive video too. Their lack of published media must
    // not make a large meeting look like a one-to-one call.
    this.roomPeerCount = state.members ? Math.max(0, state.members.length - 1) : null;
    this.opts.onRoomState?.(state);
    if (this.localCamSender) void this.applyCameraSendPlan(this.localCamSender, false);
  }

  private meetRemoteCount(): number {
    return Math.max(1, this.roomPeerCount ?? this.meetStreams.size);
  }

  /**
   * Sets the camera sender's ceilings from the captured size and the path to
   * the host: the captured size on a good direct path, scaled down in the
   * encoder on a relay or a lossy one. These are ceilings only; the browser's
   * congestion control still picks the live bitrate under them.
   */
  private async applyCameraSendPlan(sender: RTCRtpSender, force: boolean): Promise<void> {
    const track = sender.track;
    if (track?.kind !== 'video') return;
    const settings = track.getSettings?.() ?? {};
    const link = linkCondition(this.snap.hostStats);
    const remotes = this.meetRemoteCount();
    const plan = cameraSendPlan(settings, link, remotes);
    const simPlan = cameraSimulcastEncodings(settings, link, remotes);
    try {
      const params = sender.getParameters();
      if (params.encodings && params.encodings.length > 1) {
        if (!force && sameCameraSimulcastEncodings(this.cameraSimulcast, simPlan)) return;
        const byRid = new Map(simPlan.map((layer) => [layer.rid, layer]));
        for (const enc of params.encodings) {
          const target = enc.rid ? byRid.get(enc.rid as CameraSimulcastEncoding['rid']) : undefined;
          if (!target) continue;
          enc.active = target.active;
          enc.maxBitrate = target.maxBitrate;
          enc.maxFramerate = target.maxFramerate;
          enc.scaleResolutionDownBy = target.scaleResolutionDownBy;
        }
        params.degradationPreference = plan.degradationPreference;
        await sender.setParameters(params);
        this.cameraSimulcast = simPlan;
        this.cameraPlan = plan;
        return;
      }
      if (!force && sameCameraSendPlan(this.cameraPlan, plan)) return;
      if (!params.encodings || params.encodings.length === 0) {
        params.encodings = [{}];
      }
      params.encodings[0].maxBitrate = plan.maxBitrate;
      params.encodings[0].maxFramerate = plan.maxFramerate;
      params.encodings[0].scaleResolutionDownBy = plan.scaleResolutionDownBy;
      params.degradationPreference = plan.degradationPreference;
      await sender.setParameters(params);
      this.cameraPlan = plan;
    } catch {
      // Ignore browsers that reject pre-negotiation setParameters; the next
      // host report retries.
      this.cameraPlan = null;
      this.cameraSimulcast = null;
    }
  }

  private async renegotiateLocalOffer(): Promise<void> {
    this.sigChain = this.sigChain
      .then(async () => {
        if (!this.pc || !this.socket) return;
        const offer = await this.pc.createOffer();
        const upgradedSdp = offer.sdp ? upgradeOfferVideoLevels(offer.sdp) : offer.sdp;
        let finalOffer: RTCSessionDescriptionInit = offer;
        if (upgradedSdp && upgradedSdp !== offer.sdp) {
          try {
            await this.pc.setLocalDescription({ type: offer.type, sdp: upgradedSdp });
            finalOffer = { type: offer.type, sdp: upgradedSdp };
          } catch {
            await this.pc.setLocalDescription(offer);
          }
        } else {
          await this.pc.setLocalDescription(offer);
        }
        this.socket.send({
          version: PROTOCOL_VERSION,
          type: 'sdp_offer',
          room_id: this.opts.roomId,
          sender_id: this.opts.participantId,
          target_id: 'p_host',
          sent_at: new Date().toISOString(),
          payload: { sdp: finalOffer.sdp },
        });
      })
      .catch((err) => {
        this.updateMeetLocal({
          error: err instanceof Error ? err.message : 'Unable to renegotiate Meet media',
        });
      });
    await this.sigChain;
  }

  private emitMeetStreams(): void {
    if (!this.opts.onMeetStreams) return;
    const list: MeetPeerStream[] = [];
    for (const [peerId, stream] of this.meetStreams.entries()) {
      const tracks = stream.getTracks().filter((t) => t.readyState === 'live');
      if (tracks.length === 0) continue;
      list.push({
        peerId,
        stream,
        // Rely on track lifecycle + authoritative room_state.cam_on rather than
        // transient track.muted jitter so brief packet gaps never unmount <video>.
        hasVideo: tracks.some((t) => t.kind === 'video' && t.enabled),
        hasAudio: tracks.some((t) => t.kind === 'audio' && t.enabled),
      });
    }
    this.opts.onMeetStreams(list);
  }

  private updateMeetLocal(patch: Partial<MeetLocalState>): void {
    this.meetLocal = { ...this.meetLocal, ...patch };
    this.opts.onMeetLocalChange?.(this.meetLocal);
  }

  private update(patch: Partial<WebRTCSessionSnapshot>): void {
    this.snap = { ...this.snap, ...patch };
    if (
      patch.inputGranted === false &&
      (!this.pendingMove?.target_id || this.pendingMove.target_id === HOST_PEER_ID)
    ) {
      this.pendingMove = null;
    }
    if (this.snap.recentLockedPointerMove && !this.canShowLockedPointerReceipt()) {
      if (this.lockedPointerTimer !== null) window.clearTimeout(this.lockedPointerTimer);
      this.lockedPointerTimer = null;
      this.snap.recentLockedPointerMove = false;
    }
    this.opts.onSnapshot(this.snap);
  }
}

export interface HostScreenShareState {
  active: boolean;
  connecting: boolean;
  connectionState: RTCPeerConnectionState | 'idle';
  error: string | null;
}

export interface TailAssistHostSharerOptions {
  roomId: string;
  token: string;
  /** Signaling publisher ID — defaults to p_host_share; pass p_share_<participantId> for joined browser guests. */
  publisherId?: string;
  onStateChange: (state: HostScreenShareState) => void;
  onLocalStream: (stream: MediaStream | null) => void;
}

/**
 * Publishes the host's real OS display/window via browser getDisplayMedia
 * (native Wayland ScreenCast portal, macOS ScreenCaptureKit, Windows DXGI)
 * straight into the local Go Pion host (p_host_share), which relays VP8/Opus
 * to every approved viewer in the room with zero CPU overhead.
 */
export class TailAssistHostSharer {
  private readonly opts: TailAssistHostSharerOptions;
  private socket: SignalingSocket | null = null;
  private pc: RTCPeerConnection | null = null;
  private stream: MediaStream | null = null;
  private pendingICE: RTCIceCandidateInit[] = [];
  private remoteDescSet = false;
  private offerStarted = false;
  private videoSender: RTCRtpSender | null = null;
  private sourceWidth = 0;
  private sourceHeight = 0;
  /** The rung last asked of the encoder, whether applied or still pending. */
  private wantedRung = '';
  /** Rung changes run one at a time, in the order the host sent them. */
  private rungQueue: Promise<void> = Promise.resolve();

  getPeerConnection(): RTCPeerConnection | null {
    return this.pc;
  }

  constructor(opts: TailAssistHostSharerOptions) {
    this.opts = opts;
  }

  async start(): Promise<boolean> {
    this.stop();
    if (!navigator.mediaDevices?.getDisplayMedia) {
      this.opts.onStateChange({
        active: false,
        connecting: false,
        connectionState: 'idle',
        error: 'Screen picker requires HTTPS or localhost.',
      });
      return false;
    }

    this.opts.onStateChange({
      active: false,
      connecting: true,
      connectionState: 'connecting',
      error: null,
    });

    try {
      const stream = await navigator.mediaDevices.getDisplayMedia({
        video: SCREEN_CAPTURE_CONSTRAINTS,
        audio: true,
      });
      this.stream = stream;
      this.opts.onLocalStream(stream);

      const videoTrack = stream.getVideoTracks()[0];
      if (videoTrack) {
        if ('contentHint' in videoTrack) {
          videoTrack.contentHint = 'detail';
        }
        videoTrack.onended = () => {
          this.stop();
        };
      }

      const pubId = this.opts.publisherId ?? HOST_SCREEN_PUBLISHER_ID;
      this.socket = new SignalingSocket({
        roomId: this.opts.roomId,
        participantId: pubId,
        token: this.opts.token,
        onStateChange: (wsState) => {
          if (wsState === 'connected' && !this.offerStarted) {
            void this.negotiate(stream);
          }
        },
        onMessage: (env) => {
          void this.handleSignal(env);
        },
      });
      this.socket.connect();
      return true;
    } catch (err) {
      const cancelled = err instanceof DOMException && err.name === 'NotAllowedError';
      this.opts.onStateChange({
        active: false,
        connecting: false,
        connectionState: 'idle',
        error: cancelled ? null : err instanceof Error ? err.message : 'Screen sharing failed',
      });
      this.opts.onLocalStream(null);
      return false;
    }
  }

  stop(): void {
    this.offerStarted = false;
    this.remoteDescSet = false;
    this.pendingICE = [];
    this.videoSender = null;

    if (this.stream) {
      for (const t of this.stream.getTracks()) {
        t.onended = null;
        t.stop();
      }
      this.stream = null;
    }
    this.opts.onLocalStream(null);

    if (this.pc) {
      this.pc.close();
      this.pc = null;
    }
    if (this.socket) {
      this.socket.close();
      this.socket = null;
    }
    this.opts.onStateChange({
      active: false,
      connecting: false,
      connectionState: 'idle',
      error: null,
    });
  }

  private async negotiate(stream: MediaStream): Promise<void> {
    this.offerStarted = true;
    try {
      const iceServers = await resolveICEServers(
        this.opts.roomId,
        this.opts.token,
        this.opts.publisherId,
      );
      const pc = new RTCPeerConnection({ iceServers });
      this.pc = pc;
      this.remoteDescSet = false;
      this.pendingICE = [];

      for (const track of stream.getTracks()) {
        const transceiver = pc.addTransceiver(track, {
          direction: 'sendonly',
          streams: [stream],
        });
        if (track.kind === 'video') {
          this.videoSender = transceiver.sender;
          const settings = track.getSettings();
          this.sourceWidth = settings.width ?? 0;
          this.sourceHeight = settings.height ?? 0;
          if (typeof transceiver.setCodecPreferences === 'function') {
            const caps = RTCRtpReceiver.getCapabilities?.('video');
            if (caps?.codecs) {
              const vp8 = caps.codecs.filter((c) => c.mimeType.toLowerCase() === 'video/vp8');
              const rest = caps.codecs.filter((c) => c.mimeType.toLowerCase() !== 'video/vp8');
              if (vp8.length > 0) {
                transceiver.setCodecPreferences([...vp8, ...rest]);
              }
            }
          }
          // Start on a moderate rung. The host's ladder raises it (up to the
          // captured size at 60 fps) once it has measured the viewers' paths.
          this.wantedRung = '';
          await this.applyQualityOverride(SCREEN_SHARE_INITIAL_RUNG, 'maintain-resolution');
        }
      }

      const pubId = this.opts.publisherId ?? HOST_SCREEN_PUBLISHER_ID;
      pc.onicecandidate = (event) => {
        if (!event.candidate || !this.socket) return;
        this.socket.send({
          version: PROTOCOL_VERSION,
          type: 'ice_candidate',
          room_id: this.opts.roomId,
          sender_id: pubId,
          target_id: 'p_host',
          sent_at: new Date().toISOString(),
          payload: event.candidate.toJSON(),
        });
      };

      pc.onconnectionstatechange = () => {
        const connected = pc.connectionState === 'connected';
        this.opts.onStateChange({
          active: connected || pc.connectionState === 'connecting',
          connecting: pc.connectionState === 'connecting' || pc.connectionState === 'new',
          connectionState: pc.connectionState,
          error: pc.connectionState === 'failed' ? 'Screen stream disconnected' : null,
        });
      };

      const offer = await pc.createOffer();
      await pc.setLocalDescription(offer);

      this.socket?.send({
        version: PROTOCOL_VERSION,
        type: 'sdp_offer',
        room_id: this.opts.roomId,
        sender_id: pubId,
        target_id: 'p_host',
        sent_at: new Date().toISOString(),
        payload: { sdp: offer.sdp },
      });
    } catch (err) {
      this.opts.onStateChange({
        active: false,
        connecting: false,
        connectionState: 'failed',
        error: err instanceof Error ? err.message : 'Unable to start screen stream',
      });
    }
  }

  private async handleSignal(env: SignalEnvelope): Promise<void> {
    if (!this.pc) return;
    if (env.type === 'quality_override') {
      await this.applyQualityOverride(env.payload as QualityOverridePayload | undefined);
      return;
    }
    if (env.type === 'sdp_answer') {
      const payload = env.payload as SDPPayload | undefined;
      if (!payload?.sdp) return;
      await this.pc.setRemoteDescription({ type: 'answer', sdp: payload.sdp });
      this.remoteDescSet = true;
      for (const cand of this.pendingICE) {
        await this.pc.addIceCandidate(cand);
      }
      this.pendingICE = [];
    } else if (env.type === 'ice_candidate') {
      const cand = env.payload as RTCIceCandidateInit | undefined;
      if (!cand?.candidate) return;
      if (!this.remoteDescSet) {
        this.pendingICE.push(cand);
        return;
      }
      await this.pc.addIceCandidate(cand);
    }
  }

  /**
   * Applies an encoder rung chosen by the host's adaptive ladder. Advisory: a
   * browser that rejects the parameters simply keeps its current encoding.
   */
  private async applyQualityOverride(
    payload: QualityOverridePayload | undefined,
    degradationPreference?: RTCDegradationPreference,
  ): Promise<void> {
    const sender = this.videoSender;
    if (!sender || !payload || typeof payload.bitrate_kbps !== 'number') return;

    // The capture size can change mid-share (a resized window, a new display mode).
    const settings = sender.track?.getSettings?.();
    if (settings?.width && settings.height) {
      this.sourceWidth = settings.width;
      this.sourceHeight = settings.height;
    }
    const next = screenShareEncoding(payload, this.sourceWidth, this.sourceHeight);
    // The host repeats the rung in force; only a change touches the encoder.
    // Compare with the rung last asked for, not the one last applied: two
    // changes can arrive while the first is still being applied, and the
    // second must not be dropped as a repeat of the rung before it.
    const key = JSON.stringify(next);
    if (key === this.wantedRung) return;
    this.wantedRung = key;

    const apply = this.rungQueue.then(async () => {
      // A newer rung arrived while this one waited; that one wins.
      if (key !== this.wantedRung) return;
      try {
        const params = sender.getParameters();
        if (!params.encodings || params.encodings.length === 0) {
          params.encodings = [{}];
        }
        Object.assign(params.encodings[0], next);
        if (degradationPreference) params.degradationPreference = degradationPreference;
        await sender.setParameters(params);
      } catch {
        // Ignore browsers that reject mid-session parameter changes. The
        // host repeats the rung in force, so its next copy tries again.
        if (key === this.wantedRung) this.wantedRung = '';
      }
    });
    this.rungQueue = apply;
    await apply;
  }
}
