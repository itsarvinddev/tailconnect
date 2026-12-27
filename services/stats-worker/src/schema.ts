import type {
  TelemetryConnectionType,
  TelemetryDurationBucket,
  TelemetryEvent,
  TelemetryParticipantsBucket,
  TelemetrySessionMode,
} from '@tailconnect/protocol';
import { INSTALLER_SUFFIX_RE } from './assets';
import type { CrashComponent, CrashEvent, CrashKind, SiteEvent } from './types';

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

const CRASH_KEYS = new Set([
  ...HEARTBEAT_KEYS,
  'component',
  'kind',
  'error_class',
  'fingerprint',
  'frames',
]);
const ALLOWED_COMPONENTS = new Set<CrashComponent>(['agent', 'desktop', 'web']);
const ALLOWED_KINDS = new Set<CrashKind>(['panic', 'fatal', 'js_error', 'js_rejection']);
const ERROR_CLASS_RE = /^[A-Za-z0-9 _.:()-]{1,80}$/;
const FINGERPRINT_RE = /^[0-9a-f]{16}$/;
const FRAME_RE = /^[A-Za-z0-9_./()*[\]{}<>$:@+?-]{1,160}$/;
const MAX_FRAMES = 16;

const SITE_PATH_RE = /^\/[a-z0-9/-]{0,63}$/;
const SITE_REF_RE = /^[a-z0-9.-]{1,100}$/;

export type ValidationResult =
  { ok: true; event: TelemetryEvent | CrashEvent } | { ok: false; error: string };

export type SiteValidationResult = { ok: true; event: SiteEvent } | { ok: false; error: string };

export function validateTelemetryEvent(raw: unknown, now = new Date()): ValidationResult {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, error: 'event payload must be a JSON object' };
  }

  const obj = raw as Record<string, unknown>;
  const type = obj.type;
  if (type !== 'heartbeat' && type !== 'session_end' && type !== 'crash') {
    return { ok: false, error: 'type must be "heartbeat", "session_end" or "crash"' };
  }

  const allowedKeys =
    type === 'heartbeat' ? HEARTBEAT_KEYS : type === 'crash' ? CRASH_KEYS : SESSION_END_KEYS;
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

  if (type === 'crash') {
    return validateCrash(obj, {
      install_hash: obj.install_hash,
      os: obj.os as CrashEvent['os'],
      arch: obj.arch as CrashEvent['arch'],
      app_version: obj.app_version,
      day: obj.day,
    });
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

type CrashBase = Pick<CrashEvent, 'install_hash' | 'os' | 'arch' | 'app_version' | 'day'>;

function validateCrash(obj: Record<string, unknown>, base: CrashBase): ValidationResult {
  if (
    typeof obj.component !== 'string' ||
    !ALLOWED_COMPONENTS.has(obj.component as CrashComponent)
  ) {
    return { ok: false, error: 'component must be agent, desktop, or web' };
  }
  if (typeof obj.kind !== 'string' || !ALLOWED_KINDS.has(obj.kind as CrashKind)) {
    return { ok: false, error: 'kind must be panic, fatal, js_error, or js_rejection' };
  }
  if (typeof obj.error_class !== 'string' || !ERROR_CLASS_RE.test(obj.error_class)) {
    return { ok: false, error: 'error_class has unsupported characters or length' };
  }
  if (typeof obj.fingerprint !== 'string' || !FINGERPRINT_RE.test(obj.fingerprint)) {
    return { ok: false, error: 'fingerprint must be 16 lowercase hex characters' };
  }
  const frames = obj.frames;
  if (
    !Array.isArray(frames) ||
    frames.length === 0 ||
    frames.length > MAX_FRAMES ||
    !frames.every((f) => typeof f === 'string' && FRAME_RE.test(f))
  ) {
    return { ok: false, error: 'frames must be 1 to 16 sanitized stack frames' };
  }
  return {
    ok: true,
    event: {
      schema_version: 1,
      type: 'crash',
      ...base,
      component: obj.component as CrashComponent,
      kind: obj.kind as CrashKind,
      error_class: obj.error_class,
      fingerprint: obj.fingerprint,
      frames: frames as string[],
    },
  };
}

export function validateSiteEvent(raw: unknown): SiteValidationResult {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    return { ok: false, error: 'site event must be a JSON object' };
  }
  const obj = raw as Record<string, unknown>;
  if (obj.type === 'pageview') {
    if (Object.keys(obj).some((k) => k !== 'type' && k !== 'path' && k !== 'ref')) {
      return { ok: false, error: 'unexpected field' };
    }
    if (typeof obj.path !== 'string' || !SITE_PATH_RE.test(obj.path)) {
      return { ok: false, error: 'path is not a site path' };
    }
    if (obj.ref !== undefined && (typeof obj.ref !== 'string' || !SITE_REF_RE.test(obj.ref))) {
      return { ok: false, error: 'ref must be a hostname' };
    }
    return {
      ok: true,
      event: obj.ref
        ? { type: 'pageview', path: obj.path, ref: obj.ref as string }
        : { type: 'pageview', path: obj.path },
    };
  }
  if (obj.type === 'download') {
    if (Object.keys(obj).some((k) => k !== 'type' && k !== 'asset' && k !== 'source')) {
      return { ok: false, error: 'unexpected field' };
    }
    if (typeof obj.asset !== 'string' || !INSTALLER_SUFFIX_RE.test(obj.asset)) {
      return { ok: false, error: 'asset is not a release package' };
    }
    if (obj.source !== 'quick' && obj.source !== 'list') {
      return { ok: false, error: 'source must be quick or list' };
    }
    return { ok: true, event: { type: 'download', asset: obj.asset, source: obj.source } };
  }
  return { ok: false, error: 'type must be pageview or download' };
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
