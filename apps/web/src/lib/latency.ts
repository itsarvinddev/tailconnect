import type { LatencyProbe } from '@tailconnect/protocol';

export interface HostFrame {
  rtp: number;
  readHostMs: number;
  sendMs: number;
  encodeMs: number | null;
  bytes: number;
  key: boolean;
}

export interface ViewerFrame {
  rtp: number;
  receiveMs: number;
  presentMs: number;
  displayMs: number;
  decodeMs: number | null;
}

export interface StageSample {
  atMs: number;
  key: boolean;
  encode: number | null;
  host: number;
  network: number;
  buffer: number;
  decode: number | null;
  display: number;
  total: number;
}

export interface StageStat {
  p50: number;
  p95: number;
}

export type StageName = 'encode' | 'host' | 'network' | 'buffer' | 'decode' | 'display' | 'total';

export interface LatencySummary {
  frames: number;
  windowMs: number;
  stages: Record<StageName, StageStat | null>;
  clockUncertaintyMs: number | null;
  source: 'native' | 'relayed' | 'unknown';
  viewerTimings: boolean;
  keyframes: number;
  keyframeTotalMs: number | null;
}

const WINDOW_MS = 5000;
const CLOCK_WINDOW_MS = 30_000;
const MAX_ROUND_TRIP_MS = 2000;
const MAX_PENDING_FRAMES = 600;
const MAX_STAGE_MS = 10_000;

function finite(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}

function stage(value: number): number {
  return Math.min(MAX_STAGE_MS, Math.max(0, value));
}

interface ClockSample {
  offsetMs: number;
  roundTripMs: number;
  atMs: number;
}

export class ClockSync {
  private samples: ClockSample[] = [];

  add(clientSentMs: number, hostMs: number, clientReceivedMs: number): void {
    if (!finite(clientSentMs) || !finite(hostMs) || !finite(clientReceivedMs)) return;
    const roundTripMs = clientReceivedMs - clientSentMs;
    if (roundTripMs < 0 || roundTripMs > MAX_ROUND_TRIP_MS) return;
    this.samples.push({
      offsetMs: hostMs - (clientSentMs + clientReceivedMs) / 2,
      roundTripMs,
      atMs: clientReceivedMs,
    });
    const oldest = clientReceivedMs - CLOCK_WINDOW_MS;
    while (this.samples.length > 1 && (this.samples[0]?.atMs ?? 0) < oldest) this.samples.shift();
  }

  best(): { offsetMs: number; uncertaintyMs: number } | null {
    let best: ClockSample | null = null;
    for (const sample of this.samples) {
      if (!best || sample.roundTripMs < best.roundTripMs) best = sample;
    }
    return best ? { offsetMs: best.offsetMs, uncertaintyMs: best.roundTripMs / 2 } : null;
  }
}

export function hostFramesFromProbe(probe: LatencyProbe): HostFrame[] {
  const { rtp, age_us: age, send_us: send, encode_us: encode, bytes, key, host_ms: hostMs } = probe;
  if (!finite(hostMs) || !Array.isArray(rtp) || !Array.isArray(age) || !Array.isArray(send)) {
    return [];
  }
  const out: HostFrame[] = [];
  for (let i = 0; i < rtp.length; i++) {
    const ts = rtp[i];
    const ageUs = age[i];
    const sendUs = send[i];
    if (!finite(ts) || !finite(ageUs) || !finite(sendUs) || ageUs < 0 || sendUs < 0) continue;
    const encodeUs = encode?.[i];
    out.push({
      rtp: ts >>> 0,
      readHostMs: hostMs - ageUs / 1000,
      sendMs: sendUs / 1000,
      encodeMs: finite(encodeUs) && encodeUs > 0 ? encodeUs / 1000 : null,
      bytes: finite(bytes?.[i]) ? (bytes?.[i] ?? 0) : 0,
      key: key?.[i] === true,
    });
  }
  return out;
}

export interface FrameMetadata {
  presentationTime?: number;
  expectedDisplayTime?: number;
  receiveTime?: number;
  rtpTimestamp?: number;
  processingDuration?: number;
}

export function viewerFrameFromMetadata(metadata: FrameMetadata): ViewerFrame | null {
  const { rtpTimestamp, receiveTime, presentationTime, expectedDisplayTime } = metadata;
  if (!finite(rtpTimestamp) || !finite(receiveTime) || !finite(presentationTime)) return null;
  if (presentationTime < receiveTime) return null;
  // W3C requestVideoFrameCallback reports processingDuration in seconds, while presentationTime and receiveTime are in milliseconds.
  const decodeSeconds = metadata.processingDuration;
  return {
    rtp: rtpTimestamp >>> 0,
    receiveMs: receiveTime,
    presentMs: presentationTime,
    displayMs:
      finite(expectedDisplayTime) && expectedDisplayTime >= presentationTime
        ? expectedDisplayTime
        : presentationTime,
    decodeMs: finite(decodeSeconds) && decodeSeconds >= 0 ? decodeSeconds * 1000 : null,
  };
}

export function joinFrame(host: HostFrame, viewer: ViewerFrame, offsetMs: number): StageSample {
  const sentViewerMs = host.readHostMs + host.sendMs - offsetMs;
  const hostMs = stage(host.sendMs);
  const network = stage(viewer.receiveMs - sentViewerMs);
  const waited = stage(viewer.presentMs - viewer.receiveMs);
  const decode = viewer.decodeMs === null ? null : Math.min(stage(viewer.decodeMs), waited);
  const buffer = waited - (decode ?? 0);
  const display = stage(viewer.displayMs - viewer.presentMs);
  const encode = host.encodeMs === null ? null : stage(host.encodeMs);
  return {
    atMs: viewer.displayMs,
    key: host.key,
    encode,
    host: hostMs,
    network,
    buffer,
    decode,
    display,
    total: (encode ?? 0) + hostMs + network + waited + display,
  };
}

export function percentile(values: number[], p: number): number | null {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  const rank = Math.ceil((p / 100) * sorted.length);
  return sorted[Math.min(sorted.length, Math.max(1, rank)) - 1] ?? null;
}

function stat(values: number[]): StageStat | null {
  const p50 = percentile(values, 50);
  const p95 = percentile(values, 95);
  return p50 === null || p95 === null ? null : { p50, p95 };
}

function trimMap<V>(map: Map<number, V>): void {
  while (map.size > MAX_PENDING_FRAMES) {
    const oldest = map.keys().next();
    if (oldest.done) return;
    map.delete(oldest.value);
  }
}

export class LatencyTracker {
  readonly clock = new ClockSync();
  private readonly host = new Map<number, HostFrame>();
  private readonly viewer = new Map<number, ViewerFrame>();
  private samples: StageSample[] = [];
  private hostOnly: { atMs: number; encode: number | null; host: number }[] = [];
  private source: LatencySummary['source'] = 'unknown';
  private sawViewerFrame = false;
  private nextSeq = 0;

  get next(): number {
    return this.nextSeq;
  }

  addProbeReply(probe: LatencyProbe, clientReceivedMs: number): void {
    if (finite(probe.host_ms))
      this.clock.add(probe.client_sent_ms, probe.host_ms, clientReceivedMs);
    if (finite(probe.next) && probe.next >= 0) this.nextSeq = probe.next;
    const frames = hostFramesFromProbe(probe);
    if (probe.native === true) this.source = 'native';
    else if (frames.length === 0 && finite(probe.host_ms)) this.source = 'relayed';
    for (const frame of frames) {
      this.hostOnly.push({ atMs: clientReceivedMs, encode: frame.encodeMs, host: frame.sendMs });
      const seen = this.viewer.get(frame.rtp);
      if (seen) {
        this.viewer.delete(frame.rtp);
        this.join(frame, seen);
      } else {
        this.host.set(frame.rtp, frame);
      }
    }
    trimMap(this.host);
    this.expire(clientReceivedMs);
  }

  addViewerFrame(frame: ViewerFrame): void {
    this.sawViewerFrame = true;
    const sent = this.host.get(frame.rtp);
    if (sent) {
      this.host.delete(frame.rtp);
      this.join(sent, frame);
    } else {
      this.viewer.set(frame.rtp, frame);
      trimMap(this.viewer);
    }
  }

  private join(host: HostFrame, viewer: ViewerFrame): void {
    const clock = this.clock.best();
    if (!clock) return;
    this.samples.push(joinFrame(host, viewer, clock.offsetMs));
  }

  private expire(nowMs: number): void {
    const oldest = nowMs - WINDOW_MS;
    if (this.samples.some((s) => s.atMs < oldest)) {
      this.samples = this.samples.filter((s) => s.atMs >= oldest);
    }
    if (this.hostOnly.some((s) => s.atMs < oldest)) {
      this.hostOnly = this.hostOnly.filter((s) => s.atMs >= oldest);
    }
  }

  summary(nowMs: number): LatencySummary {
    this.expire(nowMs);
    const joined = this.samples;
    const pick = (name: Exclude<StageName, 'encode' | 'host'>) =>
      stat(joined.map((s) => s[name]).filter(finite));
    const keyTotals = joined.filter((s) => s.key).map((s) => s.total);
    return {
      frames: joined.length,
      windowMs: WINDOW_MS,
      stages: {
        encode: stat(this.hostOnly.map((s) => s.encode).filter(finite)),
        host: stat(this.hostOnly.map((s) => s.host)),
        network: pick('network'),
        buffer: pick('buffer'),
        decode: pick('decode'),
        display: pick('display'),
        total: pick('total'),
      },
      clockUncertaintyMs: this.clock.best()?.uncertaintyMs ?? null,
      source: this.source,
      viewerTimings: this.sawViewerFrame,
      keyframes: keyTotals.length,
      keyframeTotalMs: percentile(keyTotals, 50),
    };
  }
}

type FrameCallback = (now: number, metadata: FrameMetadata) => void;
interface FrameCallbackSource {
  requestVideoFrameCallback?: (callback: FrameCallback) => number;
  cancelVideoFrameCallback?: (handle: number) => void;
}

export function startFrameSampler(
  video: FrameCallbackSource,
  onFrame: (frame: ViewerFrame) => void,
): (() => void) | null {
  if (typeof video.requestVideoFrameCallback !== 'function') return null;
  let stopped = false;
  let handle = 0;
  const watch = () => {
    handle =
      video.requestVideoFrameCallback?.((_now, metadata) => {
        if (stopped) return;
        const frame = viewerFrameFromMetadata(metadata);
        if (frame) onFrame(frame);
        watch();
      }) ?? 0;
  };
  watch();
  return () => {
    stopped = true;
    video.cancelVideoFrameCallback?.(handle);
  };
}

function ms(value: StageStat | null): string {
  return value ? `${value.p50.toFixed(1)}/${value.p95.toFixed(1)}` : 'n/a';
}

export function latencyReportLines(summary: LatencySummary | null): string[] {
  if (!summary) return [];
  const s = summary.stages;
  const lines = [
    `LatencySource: ${summary.source}; viewer frame timing ${summary.viewerTimings ? 'available' : 'unavailable'}; ${summary.frames} frames in ${(summary.windowMs / 1000).toFixed(0)} s`,
    `LatencyStagesMs (p50/p95): encode ${ms(s.encode)}, host ${ms(s.host)}, network ${ms(s.network)}, buffer ${ms(s.buffer)}, decode ${ms(s.decode)}, display ${ms(s.display)}, total ${ms(s.total)}`,
  ];
  if (s.total && !s.encode) lines.push('LatencyNote: total starts at encoder output');
  if (summary.clockUncertaintyMs !== null) {
    lines.push(`LatencyClockErrorMs: ${summary.clockUncertaintyMs.toFixed(1)}`);
  }
  if (summary.keyframeTotalMs !== null) {
    lines.push(
      `LatencyKeyframes: ${summary.keyframes}, total p50 ${summary.keyframeTotalMs.toFixed(1)} ms`,
    );
  }
  return lines;
}
