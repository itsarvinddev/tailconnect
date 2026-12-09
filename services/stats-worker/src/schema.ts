import type {
  TelemetryConnectionType,
  TelemetryDurationBucket,
  TelemetryEvent,
  TelemetryParticipantsBucket,
  TelemetrySessionMode,
} from '@tailassist/protocol';

const HEX64_RE = /^[0-9a-f]{64}$/;
const VERSION_RE = /^[0-9A-Za-z][0-9A-Za-z._+-]{0,31}$/;
const DAY_RE = /^(\d{4})-(\d{2})-(\d{2})$/;

const ALLOWED_OS = new Set(['darwin', 'windows', 'linux']);
const ALLOWED_ARCH = new Set(['amd64', 'arm64', '386', 'arm']);
const ALLOWED_MODES = new Set<TelemetrySessionMode>(['own_device', 'meet_guest', 'group_meet']);
const ALLOWED_CONNECTIONS = new Set<TelemetryConnectionType>([
  'p2p_direct',
  'derp_relay',
  'funnel_fallback',
]);
const ALLOWED_PARTICIPANTS = new Set<TelemetryParticipantsBucket>(['2', '3_4', '5_6', '7_plus']);
const ALLOWED_DURATIONS = new Set<TelemetryDurationBucket>(['lt_5m', '5m_30m', '30m_2h', 'gt_2h']);

const HEARTBEAT_KEYS = new Set([
  'schema_version',
  'type',
  'install_hash',
  'os',
  'arch',
  'app_version',
  'day',
]);

const SESSION_END_KEYS = new Set([
  ...HEARTBEAT_KEYS,
  'mode',
  'connection',
  'participants_bucket',
  'duration_bucket',
]);

export type ValidationResult = { ok: true; event: TelemetryEvent } | { ok: false; error: string };

/**
 * Strictly validates an incoming POST /v1/event body against a closed schema.
 * Rejects any unknown properties to prevent accidental PII ingestion.
 */
export function validateTelemetryEvent(raw: unknown, now = new Date()): ValidationResult {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, error: 'event payload must be a JSON object' };
  }

  const obj = raw as Record<string, unknown>;
  const type = obj.type;
  if (type !== 'heartbeat' && type !== 'session_end') {
    return { ok: false, error: 'type must be "heartbeat" or "session_end"' };
  }

  const allowedKeys = type === 'heartbeat' ? HEARTBEAT_KEYS : SESSION_END_KEYS;
  for (const key of Object.keys(obj)) {
    if (!allowedKeys.has(key)) {
      return { ok: false, error: `unexpected field "${key}"` };
    }
  }

  if (obj.schema_version !== 1) {
    return { ok: false, error: 'schema_version must be 1' };
  }

  if (typeof obj.install_hash !== 'string' || !HEX64_RE.test(obj.install_hash)) {
    return { ok: false, error: 'install_hash must be a 64-character lowercase hex SHA-256 digest' };
  }

  if (typeof obj.os !== 'string' || !ALLOWED_OS.has(obj.os)) {
    return { ok: false, error: 'os must be darwin, windows, or linux' };
  }

  if (typeof obj.arch !== 'string' || !ALLOWED_ARCH.has(obj.arch)) {
    return { ok: false, error: 'arch must be amd64, arm64, 386, or arm' };
  }

  if (typeof obj.app_version !== 'string' || !VERSION_RE.test(obj.app_version)) {
    return { ok: false, error: 'app_version must match semver-like characters (max 32)' };
  }

  if (typeof obj.day !== 'string' || !isValidRecentDay(obj.day, now)) {
    return {
      ok: false,
      error: 'day must be a valid UTC YYYY-MM-DD within +/- 2 days of server time',
    };
  }

  const base: TelemetryEvent = {
    schema_version: 1,
    type,
    install_hash: obj.install_hash,
    os: obj.os as TelemetryEvent['os'],
    arch: obj.arch as TelemetryEvent['arch'],
    app_version: obj.app_version,
    day: obj.day,
  };

  if (type === 'heartbeat') {
    return { ok: true, event: base };
  }

  if (typeof obj.mode !== 'string' || !ALLOWED_MODES.has(obj.mode as TelemetrySessionMode)) {
    return { ok: false, error: 'mode must be own_device, meet_guest, or group_meet' };
  }
  if (
    typeof obj.connection !== 'string' ||
    !ALLOWED_CONNECTIONS.has(obj.connection as TelemetryConnectionType)
  ) {
    return { ok: false, error: 'connection must be p2p_direct, derp_relay, or funnel_fallback' };
  }
  if (
    typeof obj.participants_bucket !== 'string' ||
    !ALLOWED_PARTICIPANTS.has(obj.participants_bucket as TelemetryParticipantsBucket)
  ) {
    return { ok: false, error: 'participants_bucket must be 2, 3_4, 5_6, or 7_plus' };
  }
  if (
    typeof obj.duration_bucket !== 'string' ||
    !ALLOWED_DURATIONS.has(obj.duration_bucket as TelemetryDurationBucket)
  ) {
    return { ok: false, error: 'duration_bucket must be lt_5m, 5m_30m, 30m_2h, or gt_2h' };
  }

  return {
    ok: true,
    event: {
      ...base,
      mode: obj.mode as TelemetrySessionMode,
      connection: obj.connection as TelemetryConnectionType,
      participants_bucket: obj.participants_bucket as TelemetryParticipantsBucket,
      duration_bucket: obj.duration_bucket as TelemetryDurationBucket,
    },
  };
}

function isValidRecentDay(day: string, now: Date): boolean {
  const m = DAY_RE.exec(day);
  if (!m) return false;
  const year = Number(m[1]);
  const month = Number(m[2]);
  const dom = Number(m[3]);
  const parsed = new Date(Date.UTC(year, month - 1, dom));
  if (
    parsed.getUTCFullYear() !== year ||
    parsed.getUTCMonth() !== month - 1 ||
    parsed.getUTCDate() !== dom
  ) {
    return false;
  }

  const todayUTC = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());
  const diffDays = Math.abs(parsed.getTime() - todayUTC) / (24 * 60 * 60 * 1000);
  return diffDays <= 2;
}
