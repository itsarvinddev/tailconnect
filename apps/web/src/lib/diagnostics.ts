/**
 * Paste-ready connection diagnostics for the TailConnect viewer.
 *
 * `buildDiagnosticsReport` renders a compact `Key: Value` block that a user can
 * drop into an AI assistant, and `redactSensitive` makes sure nothing
 * identifying survives the trip: query secrets, IP literals, tailnet hostnames,
 * e-mail addresses and long opaque token runs are all replaced with
 * `<redacted>`.
 */

import { type LatencySummary, latencyReportLines } from './latency';
import type { StreamStats } from './rtcStats';
import { type SessionSample, safeCodec, safePath } from './sessionDiagnostics';

export interface DiagnosticsInput {
  userAgent: string;
  appVersion?: string;
  connectionState: string; // RTCPeerConnectionState
  iceState: string; // RTCIceConnectionState
  stats: StreamStats | null; // from rtcStats.ts
  latency?: LatencySummary | null; // from latency.ts; timings only
  samples?: SessionSample[];
}

export type SlowConnectPhase = 'ok' | 'ice-negotiating' | 'waiting-frames' | 'packets-no-decode';

const REDACTED = '<redacted>';

/** Key names (normalised to lowercase alphanumerics) whose values are secrets. */
const SECRET_KEYS = new Set([
  'token',
  'accesstoken',
  'refreshtoken',
  'idtoken',
  'authtoken',
  'sessiontoken',
  'bearertoken',
  'pin',
  'pincode',
  'room',
  'roomid',
  'roomname',
  'roomcode',
  'key',
  'apikey',
  'secretkey',
  'privatekey',
  'secret',
  'clientsecret',
  'password',
  'passwd',
  'pwd',
  'passphrase',
  'auth',
  'authorization',
  'signature',
  'session',
  'sessionid',
  'cookie',
  'credential',
  'credentials',
]);

function isSecretKey(key: string): boolean {
  const normalized = key.toLowerCase().replace(/[^a-z0-9]/g, '');
  if (SECRET_KEYS.has(normalized)) return true;
  return (
    normalized.endsWith('token') || normalized.endsWith('secret') || normalized.endsWith('password')
  );
}

// `key=value` pairs (query strings, form bodies, log lines).
const PAIR_RE = /(^|[?&;\s"'`[({,])([A-Za-z0-9_.-]{1,64})\s*=\s*([^&\s"'`<>()[\]{},]+)/g;
// `"key": "value"` / `key: value` pairs (host stats JSON, free-text notes).
const JSON_PAIR_RE = /("?)([A-Za-z0-9_.-]{1,64})("?)\s*:\s*("(?:[^"\\]|\\.)*"|[^,}\s]+)/g;
const AUTH_SCHEME_RE = /\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}/gi;
const EMAIL_RE = /[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+/g;
const TS_NET_RE = /[A-Za-z0-9._-]+\.ts\.net\b/gi;
const IPV6_BRACKET_RE = /\[[0-9A-Fa-f:.]{2,}\]/g;
const IPV6_FULL_RE = /(?<![0-9A-Fa-f:.])(?:[0-9A-Fa-f]{1,4}:){7}[0-9A-Fa-f]{1,4}(?![0-9A-Fa-f:.])/g;
const IPV6_COMPRESSED_RE =
  /(?<![0-9A-Fa-f:.])(?:[0-9A-Fa-f]{1,4}:){1,7}:(?:[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4}){0,6})?(?![0-9A-Fa-f:.])/g;
const IPV6_UNSPECIFIED_RE =
  /(?<![0-9A-Fa-f:])::(?:[0-9A-Fa-f]{1,4}(?::[0-9A-Fa-f]{1,4}){0,6})?(?![0-9A-Fa-f:.])/g;
const IPV4_RE = /(?<![\d.])\d{1,3}(?:\.\d{1,3}){3}(?![\d.])/g;
// Opaque hex / base64 / base64url runs: tokens, hashes, UUIDs, blob ids.
const LONG_RUN_RE = /[A-Za-z0-9+/_-]{24,}={0,2}/g;

type RedactionRule = (text: string) => string;

const REDACTIONS: readonly RedactionRule[] = [
  (text) =>
    text.replace(PAIR_RE, (match, lead: string, key: string) =>
      isSecretKey(key) ? `${lead}${key}=${REDACTED}` : match,
    ),
  (text) =>
    text.replace(JSON_PAIR_RE, (match, open: string, key: string, close: string) =>
      isSecretKey(key) ? `${open}${key}${close}: "${REDACTED}"` : match,
    ),
  (text) => text.replace(AUTH_SCHEME_RE, (_match, scheme: string) => `${scheme} ${REDACTED}`),
  (text) => text.replace(EMAIL_RE, REDACTED),
  (text) => text.replace(TS_NET_RE, REDACTED),
  (text) => text.replace(IPV6_BRACKET_RE, REDACTED),
  (text) => text.replace(IPV6_FULL_RE, REDACTED),
  (text) => text.replace(IPV6_COMPRESSED_RE, REDACTED),
  (text) => text.replace(IPV6_UNSPECIFIED_RE, REDACTED),
  (text) => text.replace(IPV4_RE, REDACTED),
  (text) => text.replace(LONG_RUN_RE, REDACTED),
];

/** Strips credentials and network identifiers from arbitrary text. */
export function redactSensitive(text: string): string {
  let out = typeof text === 'string' ? text : String(text ?? '');
  for (const rule of REDACTIONS) {
    out = rule(out);
  }
  return out;
}

function oneLine(value: string): string {
  return value.replace(/\s*\r?\n\s*/g, ' | ').trim();
}

function formatNumber(value: number | null | undefined, digits: number): string {
  if (typeof value !== 'number' || !Number.isFinite(value)) return 'n/a';
  return value.toFixed(digits);
}

function safeJson(value: unknown): string {
  try {
    const json = JSON.stringify(value);
    return json === undefined ? String(value) : json;
  } catch {
    return String(value);
  }
}

/** Builds a redacted, paste-ready diagnostics report (plain text, no markdown fences). */
export function buildDiagnosticsReport(input: DiagnosticsInput): string {
  const stats = input.stats;
  const lines: string[] = [];

  lines.push(`Generated: ${new Date().toISOString()}`);
  lines.push(`UserAgent: ${oneLine(String(input.userAgent ?? ''))}`);
  if (input.appVersion) lines.push(`AppVersion: ${oneLine(String(input.appVersion))}`);
  lines.push(`Connection: ${oneLine(String(input.connectionState ?? ''))}`);
  lines.push(`ICE: ${oneLine(String(input.iceState ?? ''))}`);

  if (stats) {
    const candidate = safePath(stats.candidateType);
    const path = stats.relay ? 'Relayed' : candidate ? 'Direct P2P' : 'unknown';
    lines.push(`Codec: ${safeCodec(stats.codec) || 'unknown'}`);
    lines.push(`Resolution: ${stats.width}x${stats.height}`);
    lines.push(`FPS: ${formatNumber(stats.fps, 1)}`);
    lines.push(`BitrateKbps: ${formatNumber(stats.bitrateKbps, 1)}`);
    lines.push(`RTTMs: ${formatNumber(stats.rttMs, 1)}`);
    lines.push(`PacketLossPct: ${formatNumber(stats.packetLossPct, 2)}`);
    lines.push(`JitterMs: ${formatNumber(stats.jitterMs, 1)}`);
    lines.push(`Path: ${path}${candidate ? ` (${candidate})` : ''}`);
    lines.push(`FramesDecoded: ${stats.framesDecoded}`);
    lines.push(`FramesDropped: ${stats.framesDropped}`);
    lines.push(`PacketsReceived: ${stats.packetsReceived}`);
    lines.push(`BytesReceived: ${stats.bytesReceived}`);
    if (stats.sent) {
      const { width, height, frames, fps, bitrateKbps, codec } = stats.sent;
      lines.push(
        `Sending: ${safeCodec(codec) ?? 'unknown'} ${width}x${height} ${formatNumber(fps, 1)} fps, ${formatNumber(bitrateKbps, 1)} kbps, ${frames} frames encoded`,
      );
    }
  } else {
    lines.push('Stats: none (no inbound video stream yet)');
  }
  lines.push(...latencyReportLines(input.latency ?? null));

  if (input.samples?.length) {
    lines.push('Recent session measurements (UTC)');
    for (const sample of input.samples) lines.push(oneLine(safeJson(sample)));
  }

  const header =
    'TailConnect connection diagnostic — tokens, IPs and tailnet names are redacted; ' +
    'paste this into your assistant.';

  return redactSensitive([header, ...lines].join('\n'));
}

/** Classifies why a connected peer has not produced a picture yet. */
export function classifySlowConnect(input: {
  connectionState: string;
  iceState: string;
  packetsReceived: number;
  framesDecoded: number;
  elapsedMs: number;
}): SlowConnectPhase {
  const frames = Number.isFinite(input.framesDecoded) ? input.framesDecoded : 0;
  if (frames > 0) return 'ok';

  // `connectionState` is part of the caller contract; ICE is the finer signal.
  const ice = String(input.iceState ?? '').toLowerCase();
  if (ice !== 'connected' && ice !== 'completed') return 'ice-negotiating';

  const packets = Number.isFinite(input.packetsReceived) ? input.packetsReceived : 0;
  const elapsed = Number.isFinite(input.elapsedMs) ? input.elapsedMs : 0;
  if (packets > 0 && frames === 0 && elapsed >= 2500) return 'packets-no-decode';

  return 'waiting-frames';
}
