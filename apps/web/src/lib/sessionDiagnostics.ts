import type { PeerQualityStats } from '@tailassist/protocol';
import type { LocalShareStatusResponse } from './api';
import type { WebRTCSessionSnapshot } from './webrtc';

const profiles = ['auto', 'ultra', 'high', 'fast', 'balanced', 'saver', 'low', 'clarity', 'crisp'];
const rungs = [
  'ultra_120',
  'smooth_90',
  '4k_60',
  '1440p_60',
  '1080p_30',
  'data_saver',
  '720p_15',
  'static_clarity',
];
const codecs = ['vp8', 'vp9', 'av1', 'h264', 'h265', 'hevc', 'avc', 'h265_hdr', 'opus'];
const states = [
  'idle',
  'new',
  'starting',
  'connecting',
  'checking',
  'connected',
  'completed',
  'disconnected',
  'failed',
  'closed',
  'reconnecting',
  'open',
];
const paths = ['relay', 'host', 'prflx', 'srflx', 'derp'];

export function enumValue(value: unknown, allowed: string[]) {
  return typeof value === 'string' && allowed.includes(value.toLowerCase())
    ? value.toLowerCase()
    : undefined;
}
export function safeCodec(value: unknown) {
  return enumValue(value, codecs);
}
export function safePath(value: unknown) {
  return enumValue(value, paths);
}
function metric(value: unknown) {
  return typeof value === 'number' && Number.isFinite(value)
    ? Math.round(value * 1000) / 1000
    : undefined;
}

// The protocol includes identifying fields. Never spread the object into
// support logs, even before the final redaction pass.
export function peerMetrics(peer: PeerQualityStats) {
  return {
    ice: enumValue(peer.ice_state, states),
    candidate: safePath(peer.candidate_type),
    rttMs: metric(peer.rtt_ms),
    lossRatio: metric(peer.packet_loss_ratio),
    kbps: metric(peer.bitrate_kbps),
    relayed: peer.relayed_via_derp === true || peer.candidate_type === 'relay',
    profile: enumValue(peer.quality_profile, rungs),
    override: enumValue(peer.quality_override, profiles),
    bounded: peer.quality_bounded === true,
    targetFps: metric(peer.target_fps),
    codec: safeCodec(peer.active_codec),
    hdr: peer.active_hdr === true,
    channels: metric(peer.open_channels),
  };
}

export interface SessionSampleInput {
  isHost: boolean;
  snapshot: WebRTCSessionSnapshot;
  peers: PeerQualityStats[];
  mic: boolean;
  camera: boolean;
  sharing: boolean;
  viewing: boolean;
  audioMuted: boolean;
  framesSent?: number;
  cameraSize?: MediaTrackSettings;
  localShare?: LocalShareStatusResponse | null;
}
export function sessionSample(input: SessionSampleInput) {
  const s = input.snapshot;
  return {
    time: new Date().toISOString(),
    role: input.isHost ? 'host' : 'viewer',
    signal: enumValue(s.wsState, states),
    state: enumValue(s.connectionState, states),
    ice: enumValue(s.iceState, states),
    error: Boolean(s.error),
    mic: input.mic === true,
    camera: input.camera === true,
    sharing: input.sharing === true,
    viewing: input.viewing === true,
    audioMuted: input.audioMuted === true,
    requested: enumValue(s.qualityOverride, profiles),
    framesSent: metric(input.framesSent),
    cameraWidth: metric(input.cameraSize?.width),
    cameraHeight: metric(input.cameraSize?.height),
    cameraFps: metric(input.cameraSize?.frameRate),
    rttMs: metric(s.localRttMs),
    relayed: s.relayed === true,
    publisher: input.localShare
      ? {
          targetFps: metric(input.localShare.target_fps),
          targetKbps: metric(input.localShare.bitrate_kbps),
          override: enumValue(input.localShare.quality_override, profiles),
          bounded: input.localShare.quality_bounded === true,
          pending: input.localShare.quality_pending === true,
          adaptive:
            typeof input.localShare.quality_adaptive === 'boolean'
              ? input.localShare.quality_adaptive
              : undefined,
          changeFailed: Boolean(input.localShare.quality_error),
          relayed: input.localShare.relayed === true,
          rttMs: metric(input.localShare.rtt_ms),
        }
      : undefined,
    peers: input.peers.map(peerMetrics),
  };
}

export type SessionSample = ReturnType<typeof sessionSample>;
