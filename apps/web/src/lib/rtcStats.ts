export interface StreamStats {
  codec: string;
  width: number;
  height: number;
  fps: number;
  bitrateKbps: number;
  rttMs: number | null;
  packetLossPct: number | null;
  jitterMs: number | null;
  framesDecoded: number;
  framesDropped: number;
  sampleId: string;
  packetsLost: number;
  sent: {
    width: number;
    height: number;
    frames: number;
    bytes: number;
    fps: number;
    bitrateKbps: number;
    codec: string;
  } | null;
  packetsReceived: number;
  bytesReceived: number;
  relay: boolean;
  candidateType: string;
  timestamp: number;
}

type RawStat = Record<string, unknown>;

function isRecord(value: unknown): value is RawStat {
  return typeof value === 'object' && value !== null;
}

function readNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function readString(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function nowMs(): number {
  return typeof performance !== 'undefined' && typeof performance.now === 'function'
    ? performance.now()
    : Date.now();
}

function clampPct(value: number): number {
  if (!Number.isFinite(value)) return 0;
  return Math.min(100, Math.max(0, value));
}

function collectStats(report: RTCStatsReport | null | undefined): RawStat[] {
  const out: RawStat[] = [];
  if (!report) return out;
  try {
    const maybeForEach = (report as { forEach?: unknown }).forEach;
    if (typeof maybeForEach === 'function') {
      (report as RTCStatsReport).forEach((value) => {
        if (isRecord(value)) out.push(value);
      });
      return out;
    }

    const iterable = report as unknown as Iterable<unknown>;
    if (typeof iterable[Symbol.iterator] === 'function') {
      for (const entry of iterable) {
        if (Array.isArray(entry)) {
          const value = entry[1];
          if (isRecord(value)) out.push(value);
        } else if (isRecord(entry)) {
          out.push(entry);
        }
      }
    }
  } catch {}
  return out;
}

function isVideoInbound(stat: RawStat): boolean {
  if (readString(stat.type) !== 'inbound-rtp') return false;
  const kind = readString(stat.kind) || readString(stat.mediaType);
  if (kind) return kind === 'video';
  return readNumber(stat.framesDecoded) !== null || readNumber(stat.frameWidth) !== null;
}

function pickVideoInbound(stats: RawStat[], trackId?: string): RawStat | null {
  if (trackId) {
    const streams = stats.filter(isVideoInbound);
    const match = streams.find((s) => s.trackIdentifier === trackId);
    if (match || streams.some((s) => s.trackIdentifier) || streams.length > 1) return match ?? null;
  }
  let best: RawStat | null = null;
  let bestScore = -1;
  for (const stat of stats) {
    if (!isVideoInbound(stat)) continue;
    const frames = readNumber(stat.framesDecoded);
    const score = (frames !== null ? 2 : 0) + (frames !== null && frames > 0 ? 1 : 0);
    if (score > bestScore) {
      best = stat;
      bestScore = score;
    }
  }
  return best;
}

interface PairInfo {
  rttMs: number | null;
  relay: boolean;
  candidateType: string;
}

function pickCandidatePair(stats: RawStat[]): PairInfo {
  const candidates = new Map<string, RawStat>();
  let selectedPairId = '';

  for (const stat of stats) {
    const type = readString(stat.type);
    if (type === 'local-candidate' || type === 'remote-candidate') {
      const id = readString(stat.id);
      if (id) candidates.set(id, stat);
    } else if (type === 'transport' && !selectedPairId) {
      selectedPairId = readString(stat.selectedCandidatePairId);
    }
  }

  const pairs = stats.filter((stat) => readString(stat.type) === 'candidate-pair');
  const chosen =
    (selectedPairId ? pairs.find((pair) => readString(pair.id) === selectedPairId) : undefined) ??
    pairs.find((pair) => pair.nominated === true) ??
    pairs.find((pair) => readString(pair.state) === 'succeeded') ??
    null;

  if (!chosen) return { rttMs: null, relay: false, candidateType: '' };

  const rttSeconds = readNumber(chosen.currentRoundTripTime);
  const localType = readString(candidates.get(readString(chosen.localCandidateId))?.candidateType);
  const remoteType = readString(
    candidates.get(readString(chosen.remoteCandidateId))?.candidateType,
  );

  return {
    rttMs: rttSeconds === null ? null : rttSeconds * 1000,
    relay: localType === 'relay' || remoteType === 'relay',
    candidateType: remoteType === 'relay' ? 'relay' : localType || remoteType || '',
  };
}

function emptyStats(timestamp: number): StreamStats {
  return {
    codec: '',
    width: 0,
    height: 0,
    fps: 0,
    bitrateKbps: 0,
    rttMs: null,
    packetLossPct: null,
    jitterMs: null,
    framesDecoded: 0,
    framesDropped: 0,
    sampleId: '',
    packetsLost: 0,
    sent: null,
    packetsReceived: 0,
    bytesReceived: 0,
    relay: false,
    candidateType: '',
    timestamp,
  };
}

export function sampleStreamStats(
  report: RTCStatsReport,
  prev: StreamStats | null,
  trackId?: string,
): StreamStats {
  const timestamp = nowMs();

  try {
    const stats = collectStats(report);

    const byId = new Map<string, RawStat>();
    for (const stat of stats) {
      const id = readString(stat.id);
      if (id) byId.set(id, stat);
    }

    const video = pickVideoInbound(stats, trackId);
    const sender = stats.find(
      (stat) =>
        stat.type === 'outbound-rtp' &&
        (stat.kind ?? stat.mediaType) === 'video' &&
        (stat.framesEncoded !== undefined || stat.frameWidth !== undefined) &&
        stat.active !== false,
    );
    const sampleId = [
      video?.id,
      video?.ssrc,
      video?.trackIdentifier,
      sender?.id,
      sender?.ssrc,
      sender?.mediaSourceId,
    ].join(':');
    const pair = pickCandidatePair(stats);

    const mimeType = readString(video ? byId.get(readString(video.codecId))?.mimeType : '');
    const codec = mimeType.replace(/^[a-z0-9.+-]+\//i, '');

    const width = readNumber(video?.frameWidth) ?? 0;
    const height = readNumber(video?.frameHeight) ?? 0;
    const framesDecoded = readNumber(video?.framesDecoded) ?? 0;
    const framesDropped = readNumber(video?.framesDropped) ?? 0;
    const packetsReceived = readNumber(video?.packetsReceived) ?? 0;
    const packetsLost = readNumber(video?.packetsLost) ?? 0;
    const bytesReceived = readNumber(video?.bytesReceived) ?? 0;
    const jitterSeconds = readNumber(video?.jitter);

    const elapsedMs = prev ? timestamp - prev.timestamp : 0;
    const hasDelta = prev?.sampleId === sampleId && Number.isFinite(elapsedMs) && elapsedMs > 0;

    let fps = 0;
    if (hasDelta) {
      const deltaFrames = framesDecoded - (prev?.framesDecoded ?? 0);
      fps = deltaFrames > 0 ? (deltaFrames * 1000) / elapsedMs : 0;
    } else {
      fps = readNumber(video?.framesPerSecond) ?? 0;
    }

    let bitrateKbps = 0;
    if (hasDelta) {
      const deltaBytes = bytesReceived - (prev?.bytesReceived ?? 0);
      bitrateKbps = deltaBytes > 0 ? (deltaBytes * 8) / elapsedMs : 0;
    }

    let packetLossPct: number | null = null;
    const prevLost = readNumber(prev?.packetsLost);
    if (hasDelta && prevLost !== null) {
      const deltaLost = packetsLost - prevLost;
      const deltaReceived = packetsReceived - (prev?.packetsReceived ?? 0);
      if (deltaLost < 0 || deltaReceived < 0) {
        packetLossPct = 0;
      } else {
        const total = deltaLost + deltaReceived;
        packetLossPct = total > 0 ? clampPct((deltaLost / total) * 100) : 0;
      }
    } else if (video) {
      const total = packetsLost + packetsReceived;
      packetLossPct = total > 0 ? clampPct((packetsLost / total) * 100) : null;
    }

    const frames = readNumber(sender?.framesEncoded) ?? 0;
    const bytes = readNumber(sender?.bytesSent) ?? 0;
    const previousSender = hasDelta ? prev?.sent : null;
    const sent = sender
      ? {
          width: readNumber(sender.frameWidth) ?? 0,
          height: readNumber(sender.frameHeight) ?? 0,
          codec: readString(byId.get(readString(sender.codecId))?.mimeType).replace(
            /^video\//i,
            '',
          ),
          frames,
          bytes,
          fps: previousSender
            ? Math.max(0, ((frames - previousSender.frames) * 1000) / elapsedMs)
            : (readNumber(sender.framesPerSecond) ?? 0),
          bitrateKbps: previousSender
            ? Math.max(0, ((bytes - previousSender.bytes) * 8) / elapsedMs)
            : 0,
        }
      : null;
    return {
      sampleId,
      packetsLost,
      sent,
      codec,
      width,
      height,
      fps,
      bitrateKbps,
      rttMs: pair.rttMs,
      packetLossPct,
      jitterMs: jitterSeconds === null ? null : jitterSeconds * 1000,
      framesDecoded,
      framesDropped,
      packetsReceived,
      bytesReceived,
      relay: pair.relay,
      candidateType: pair.candidateType,
      timestamp,
    };
  } catch {
    return emptyStats(timestamp);
  }
}
