import type { PeerQualityStats } from '@tailconnect/protocol';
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

export interface PeerMetrics {
  ice: string | undefined;
  candidate: string | undefined;
  rttMs: number | undefined;
  lossRatio: number | undefined;
  kbps: number | undefined;
  relayed: boolean;
  profile: string | undefined;
  override: string | undefined;
  bounded: boolean;
  targetFps: number | undefined;
  codec: string | undefined;
  hdr: boolean;
  channels: number | undefined;
}

type NonIdentifyingPeerMetricFields = Pick<
  PeerQualityStats,
  | 'ice_state'
  | 'candidate_type'
  | 'rtt_ms'
  | 'packet_loss_ratio'
  | 'bitrate_kbps'
  | 'relayed_via_derp'
  | 'quality_profile'
  | 'quality_override'
  | 'quality_bounded'
  | 'target_fps'
  | 'active_codec'
  | 'active_hdr'
  | 'open_channels'
>;

function pickPeerMetrics({
  ice_state,
  candidate_type,
  rtt_ms,
  packet_loss_ratio,
  bitrate_kbps,
  relayed_via_derp,
  quality_profile,
  quality_override,
  quality_bounded,
  target_fps,
  active_codec,
  active_hdr,
  open_channels,
}: NonIdentifyingPeerMetricFields): PeerMetrics {
  return {
    ice: enumValue(ice_state, states),
    candidate: safePath(candidate_type),
    rttMs: metric(rtt_ms),
    lossRatio: metric(packet_loss_ratio),
    kbps: metric(bitrate_kbps),
    relayed: relayed_via_derp === true || candidate_type === 'relay',
    profile: enumValue(quality_profile, rungs),
    override: enumValue(quality_override, profiles),
    bounded: quality_bounded === true,
    targetFps: metric(target_fps),
    codec: safeCodec(active_codec),
    hdr: active_hdr === true,
    channels: metric(open_channels),
  };
}

export function peerMetrics(peer: PeerQualityStats): PeerMetrics {
  return pickPeerMetrics(peer);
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
