import type { CrashReportRequest } from './api';

export const MAX_CRASH_FRAMES = 16;
export const MAX_CRASH_POSTS = 5;
const MAX_FRAME_LENGTH = 160;
const FRAME_CHAR = /[A-Za-z0-9_./()*[\]{}<>$:@+?-]/;
const V8_FRAME = /^\s*at\s+(?:(.+?)\s+\()?(.+?):(\d+):(\d+)\)?\s*$/;
const GECKO_FRAME = /^\s*(.*?)@(.+?):(\d+):(\d+)\s*$/;
const ERROR_NAME = /^[A-Za-z]{1,40}$/;

export type CrashKind = CrashReportRequest['kind'];

function sanitizeFrame(raw: string): string {
  let out = '';
  for (const ch of raw.trim()) {
    if (out.length >= MAX_FRAME_LENGTH) break;
    out += FRAME_CHAR.test(ch) ? ch : '?';
  }
  return out;
}

export function assetBasename(url: string): string {
  const path = url.trim().split(/[?#]/)[0] ?? '';
  const base = path.slice(Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\')) + 1);
  return base || '?';
}

function cleanFunctionName(name: string | undefined): string {
  const trimmed = (name ?? '')
    .trim()
    .replace(/^async\s+/, '')
    .replace(/^new\s+/, '');
  if (!trimmed || trimmed.includes('://')) return '?';
  return trimmed;
}

function formatFrame(fn: string | undefined, url: string, line: string, col: string): string {
  return sanitizeFrame(`${cleanFunctionName(fn)}@${assetBasename(url)}:${line}:${col}`);
}

export function parseStack(stack: string | undefined | null): string[] {
  if (typeof stack !== 'string' || stack === '') return [];
  const lines = stack.split('\n');
  const v8 = lines.some((line) => /^\s+at\s/.test(line));
  const frames: string[] = [];
  for (const line of lines) {
    if (frames.length >= MAX_CRASH_FRAMES) break;
    if (v8) {
      const m = V8_FRAME.exec(line);
      if (m) frames.push(formatFrame(m[1], m[2] ?? '', m[3] ?? '', m[4] ?? ''));
      continue;
    }
    const m = GECKO_FRAME.exec(line);
    if (m) frames.push(formatFrame(m[1], m[2] ?? '', m[3] ?? '', m[4] ?? ''));
  }
  return frames.filter((f) => f !== '');
}

export function errorClassOf(err: unknown): string {
  const name =
    err !== null && typeof err === 'object' ? (err as { name?: unknown }).name : undefined;
  return typeof name === 'string' && ERROR_NAME.test(name) ? name : 'Error';
}

export function buildCrashReport(kind: CrashKind, err: unknown): CrashReportRequest | null {
  const stack =
    err !== null && typeof err === 'object' ? (err as { stack?: unknown }).stack : undefined;
  const frames = parseStack(typeof stack === 'string' ? stack : undefined);
  if (frames.length === 0) return null;
  return { kind, error_class: errorClassOf(err), frames };
}

export function crashKey(report: CrashReportRequest): string {
  return [report.kind, report.error_class, ...report.frames].join('\n');
}

export function createCrashReporter(post: (report: CrashReportRequest) => Promise<unknown>) {
  const seen = new Set<string>();
  let posts = 0;
  return (kind: CrashKind, err: unknown): boolean => {
    try {
      if (posts >= MAX_CRASH_POSTS) return false;
      const report = buildCrashReport(kind, err);
      if (!report) return false;
      const key = crashKey(report);
      if (seen.has(key)) return false;
      seen.add(key);
      posts += 1;
      post(report).catch(() => undefined);
      return true;
    } catch {
      return false;
    }
  };
}

export function installCrashReporter(
  target: Pick<Window, 'addEventListener'>,
  post: (report: CrashReportRequest) => Promise<unknown>,
): void {
  const report = createCrashReporter(post);
  target.addEventListener('error', (event: Event) => {
    report('js_error', (event as ErrorEvent).error);
  });
  target.addEventListener('unhandledrejection', (event: Event) => {
    report('js_rejection', (event as PromiseRejectionEvent).reason);
  });
}
