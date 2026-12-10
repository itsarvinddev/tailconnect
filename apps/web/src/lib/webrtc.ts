import {
  type AnnotationEvent,
  type ChatMessage,
  type ClipboardEvent,
  type ControlMessage,
  type CursorShapeEvent,
  type InputEvent,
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
import { decodeDataChannelText } from './dataChannel';
import { parseMeetStreamPeerId, parseScreenStreamPeerId } from './meet';
import { recommendedPlayoutDelaySec, upgradeOfferH264Level } from './sdp';
import { SignalingSocket, type SignalingSocketState } from './ws';

export { decodeDataChannelText };
export const DATA_CHANNEL_LABELS = ['control', 'input', 'clipboard', 'chat', 'files'] as const;
export type DataChannelName = (typeof DATA_CHANNEL_LABELS)[number];

export const HOST_SCREEN_PUBLISHER_ID = 'p_host_share';
export const HOST_MEET_PEER_ID = 'p_host_meet';
export const PEER_SCREEN_PUBLISHER_PREFIX = 'p_share_';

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
async function resolveICEServers(roomId: string, token: string): Promise<RTCIceServer[]> {
  try {
    const res = await api.getICEServers(roomId, token);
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
  inputSentCount: number;
  inputDeniedCount: number;
  qualityOverride: string;
  hostStats: PeerQualityStats | null;
  localRttMs: number | null;
  localCandidateType: string;
  relayed: boolean;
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
 * canonical SCTP DataChannels directly against the TailAssist Go Pion host.
 */
export class TailAssistWebRTC {
  private readonly opts: TailAssistWebRTCOptions;
  private socket: SignalingSocket | null = null;
  private pc: RTCPeerConnection | null = null;
  private channels = new Map<DataChannelName, RTCDataChannel>();
  private pendingICE: RTCIceCandidateInit[] = [];
  private remoteDescSet = false;
  private statsTimer: number | null = null;
  private offerStarted = false;
  private remoteStream: MediaStream | null = null;
  private peerScreenStreams = new Map<string, MediaStream>();
  private meetStreams = new Map<string, MediaStream>();
  private localMeetStream: MediaStream | null = null;
  private localMicSender: RTCRtpSender | null = null;
  private localCamSender: RTCRtpSender | null = null;
  private micPipeline: MicNoiseSuppressionPipeline | null = null;
  private meetLocal: MeetLocalState = { ...INITIAL_MEET_LOCAL };
  private sigChain: Promise<void> = Promise.resolve();
  private roomClosedFired = false;

  private snap: WebRTCSessionSnapshot = {
    wsState: 'closed',
    connectionState: 'idle',
    iceState: 'new',
    openChannels: [],
    inputGranted: false,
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

  sendInput(ev: InputEvent): boolean {
    // Route discrete clicks, key presses, wheel scrolls, text typing, and release_all
    // over the reliable ordered 'control' channel so packet loss can never drop mouse_up
    // or key_up events. Keep high-frequency mouse_move on unordered 'input' for lowest latency.
    const needsReliability = ev.kind !== 'mouse_move';
    if (needsReliability) {
      const ctrl = this.channels.get('control');
      if (ctrl?.readyState === 'open') {
        ctrl.send(
          JSON.stringify({
            kind: 'input_reliable',
            input: ev,
            sent_at: new Date().toISOString(),
          } satisfies ControlMessage),
        );
        this.snap = { ...this.snap, inputSentCount: this.snap.inputSentCount + 1 };
        return true;
      }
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

  async sendClipboard(text: string): Promise<boolean> {
    const ch = this.channels.get('clipboard');
    if (ch?.readyState !== 'open') return false;
    const bytes = new TextEncoder().encode(text);
    let binary = '';
    for (const b of bytes) binary += String.fromCharCode(b);
    const contentBase64 = btoa(binary);
    let digest = '0'.repeat(64);
    if (window.crypto?.subtle) {
      const hashBuf = await window.crypto.subtle.digest('SHA-256', bytes);
      digest = Array.from(new Uint8Array(hashBuf))
        .map((b) => b.toString(16).padStart(2, '0'))
        .join('');
    }
    const ev: ClipboardEvent = {
      event_id: `cb_${Date.now()}`,
      origin_peer_id: this.opts.participantId,
      mime_type: 'text/plain',
      content_base64: contentBase64,
      byte_size: bytes.byteLength,
      sha256: digest,
      sensitive: false,
      sent_at: new Date().toISOString(),
    };
    ch.send(JSON.stringify(ev));
    return true;
  }

  requestQualityOverride(profile: string): void {
    this.update({ qualityOverride: profile });
    this.sendControl({ kind: 'quality_override', quality_override: profile });
  }

  /**
   * Toggles the local Meet microphone on/off. On first enable it captures mic
   * audio via getUserMedia and performs glare-safe in-place WebRTC renegotiation
   * so HostMiniSFU forwards audio to all other room participants immediately.
   */
  async toggleMeetMic(): Promise<void> {
    if (!this.pc) {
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
        this.localMicSender = this.pc.addTrack(track, this.localMeetStream);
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
    if (!this.pc) {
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

      this.localCamSender = this.pc.addTrack(track, this.localMeetStream);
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
    const baseVideo: MediaTrackConstraints = {
      width: { ideal: 640, max: 1280 },
      height: { ideal: 360, max: 720 },
      frameRate: { ideal: 24, max: 30 },
    };
    let captured: MediaStream;
    try {
      captured = await navigator.mediaDevices.getUserMedia({
        video: deviceId ? { ...baseVideo, deviceId: { exact: deviceId } } : baseVideo,
        audio: false,
      });
    } catch {
      if (!deviceId) throw new Error('Unable to access camera');
      captured = await navigator.mediaDevices.getUserMedia({
        video: baseVideo,
        audio: false,
      });
    }
    const track = captured.getVideoTracks()[0];
    if (!track) {
      throw new Error('Camera returned no video track');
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
    if (this.statsTimer !== null) {
      window.clearInterval(this.statsTimer);
      this.statsTimer = null;
    }
    this.offerStarted = false;
    this.remoteDescSet = false;
    this.pendingICE = [];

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

    for (const ch of this.channels.values()) {
      try {
        ch.close();
      } catch {
        // ignore close errors
      }
    }
    this.channels.clear();

    if (this.pc) {
      this.pc.close();
      this.pc = null;
    }
    if (this.socket) {
      this.socket.close();
      this.socket = null;
    }
    this.remoteStream = null;

    this.update({
      wsState: 'closed',
      connectionState: 'idle',
      iceState: 'new',
      openChannels: [],
      localRttMs: null,
    });
  }

  private async startPeerNegotiation(): Promise<void> {
    this.offerStarted = true;
    try {
      const iceServers = await resolveICEServers(this.opts.roomId, this.opts.token);
      const pc = new RTCPeerConnection({ iceServers });
      this.pc = pc;
      this.remoteDescSet = false;
      this.pendingICE = [];

      // Request host screen video + audio tracks (recvonly) unless running Meet-only.
      if (this.opts.recvScreen !== false) {
        pc.addTransceiver('video', { direction: 'recvonly' });
        pc.addTransceiver('audio', { direction: 'recvonly' });
      }

      pc.ontrack = (event) => {
        const streamId = event.streams[0]?.id ?? '';
        const screenPeerId = parseScreenStreamPeerId(streamId);
        if (screenPeerId) {
          if (event.track.kind === 'video' && event.receiver) {
            const rx = event.receiver as RTCRtpReceiver & {
              playoutDelayHint?: number;
              jitterBufferTarget?: number;
            };
            try {
              if ('playoutDelayHint' in rx) rx.playoutDelayHint = 0;
              if ('jitterBufferTarget' in rx) rx.jitterBufferTarget = 0;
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
          let peerStream = this.meetStreams.get(meetPeerId);
          if (!peerStream) {
            peerStream = new MediaStream();
            this.meetStreams.set(meetPeerId, peerStream);
          }
          // Replace any stale ended/muted track of the same kind on re-enable.
          for (const existing of peerStream.getTracks()) {
            if (existing.kind === event.track.kind && existing !== event.track) {
              peerStream.removeTrack(existing);
            }
          }
          if (!peerStream.getTracks().includes(event.track)) {
            peerStream.addTrack(event.track);
          }
          const cleanupTrack = () => {
            const current = this.meetStreams.get(meetPeerId);
            if (!current) return;
            current.removeTrack(event.track);
            if (current.getTracks().length === 0) {
              this.meetStreams.delete(meetPeerId);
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
          // Keep playout latency ultra-low without forcing 0ms (which causes
          // Safari/WKWebView libwebrtc to discard multi-packet H.264 frames).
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
        this.update({ connectionState: pc.connectionState });
        if (pc.connectionState === 'connected') {
          this.startStatsPolling();
        }
      };

      pc.oniceconnectionstatechange = () => {
        this.update({ iceState: pc.iceConnectionState });
      };

      // Open the 5 canonical SCTP DataChannels matching docs/protocol.md.
      for (const label of DATA_CHANNEL_LABELS) {
        const init: RTCDataChannelInit =
          label === 'input' ? { ordered: false, maxRetransmits: 0 } : { ordered: true };
        const dc = pc.createDataChannel(label, init);
        this.channels.set(label, dc);

        dc.onopen = () => {
          this.syncOpenChannels();
          if (label === 'control') {
            this.sendControl({ kind: 'quality_request' });
            this.sendMediaState(this.meetLocal.micOn, this.meetLocal.camOn);
          }
        };
        dc.onclose = () => this.syncOpenChannels();
        dc.onmessage = (event) => {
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
      const upgradedSdp = offer.sdp ? upgradeOfferH264Level(offer.sdp) : offer.sdp;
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
            await this.pc.setLocalDescription(answer);
            this.socket?.send({
              version: PROTOCOL_VERSION,
              type: 'sdp_answer',
              room_id: this.opts.roomId,
              sender_id: this.opts.participantId,
              target_id: 'p_host',
              sent_at: new Date().toISOString(),
              payload: { sdp: answer.sdp },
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
          this.opts.onRoomState?.(body.room_state);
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
          this.opts.onRoomState?.(body.room_state);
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

  private handleControlMessage(raw: string): void {
    try {
      const msg = JSON.parse(raw) as ControlMessage;
      switch (msg.kind) {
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
            inputGranted:
              typeof msg.input_granted === 'boolean' ? msg.input_granted : this.snap.inputGranted,
          });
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
            this.opts.onRoomState?.(msg.room_state);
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

  private triggerRoomClosed(reason: string): void {
    if (this.roomClosedFired) return;
    this.roomClosedFired = true;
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
      let rttMs: number | null = null;
      let candidateType = '';
      let relayed = false;

      report.forEach((stat) => {
        if (stat.type === 'local-candidate' || stat.type === 'remote-candidate') {
          candidates.set(stat.id, { candidateType: stat.candidateType });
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
        }
      });

      this.update({ localRttMs: rttMs, localCandidateType: candidateType, relayed });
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

  private async renegotiateLocalOffer(): Promise<void> {
    this.sigChain = this.sigChain
      .then(async () => {
        if (!this.pc || !this.socket) return;
        const offer = await this.pc.createOffer();
        await this.pc.setLocalDescription(offer);
        this.socket.send({
          version: PROTOCOL_VERSION,
          type: 'sdp_offer',
          room_id: this.opts.roomId,
          sender_id: this.opts.participantId,
          target_id: 'p_host',
          sent_at: new Date().toISOString(),
          payload: { sdp: offer.sdp },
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
        hasVideo: tracks.some((t) => t.kind === 'video' && !t.muted && t.enabled),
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
        video: {
          width: { ideal: 1920, max: 2560 },
          height: { ideal: 1080, max: 1440 },
          frameRate: { ideal: 30, max: 30 },
        },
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
      const iceServers = await resolveICEServers(this.opts.roomId, this.opts.token);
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
          // Cap max bitrate for smooth low-latency desktop streaming without encoder bursts.
          try {
            const params = transceiver.sender.getParameters();
            if (!params.encodings || params.encodings.length === 0) {
              params.encodings = [{}];
            }
            params.encodings[0].maxBitrate = 4_500_000;
            params.encodings[0].maxFramerate = 30;
            params.degradationPreference = 'maintain-resolution';
            await transceiver.sender.setParameters(params);
          } catch {
            // Ignore browsers that reject pre-negotiation setParameters
          }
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
  private async applyQualityOverride(payload: QualityOverridePayload | undefined): Promise<void> {
    const sender = this.videoSender;
    if (!sender || !payload || typeof payload.bitrate_kbps !== 'number') return;

    try {
      const params = sender.getParameters();
      if (!params.encodings || params.encodings.length === 0) {
        params.encodings = [{}];
      }
      const encoding = params.encodings[0];
      encoding.maxBitrate = Math.max(100_000, payload.bitrate_kbps * 1000);
      if (payload.target_fps && payload.target_fps > 0) {
        encoding.maxFramerate = payload.target_fps;
      }
      if (
        payload.max_width &&
        payload.max_height &&
        this.sourceWidth > 0 &&
        this.sourceHeight > 0
      ) {
        const scale = Math.max(
          payload.max_width / this.sourceWidth,
          payload.max_height / this.sourceHeight,
        );
        encoding.scaleResolutionDownBy = Math.min(1, Math.max(0.25, scale));
      }
      await sender.setParameters(params);
    } catch {
      // Ignore browsers that reject mid-session parameter changes.
    }
  }
}
