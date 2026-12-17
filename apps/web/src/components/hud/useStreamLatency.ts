import { useEffect, useRef, useState } from 'react';
import { type LatencySummary, LatencyTracker, startFrameSampler } from '../../lib/latency';
import type { LatencyProbeReply } from '../../lib/webrtc';

export interface LatencySource {
  getVideo: () => HTMLVideoElement | null;
  requestProbe: (after: number) => Promise<LatencyProbeReply | null>;
}

const SETTLE_MS = 2000;
const SETTLE_INTERVAL_MS = 250;
const INTERVAL_MS = 500;
const QUIET_INTERVAL_MS = 5000;
const QUIET_AFTER_MISSES = 3;
const PUBLISH_MS = 1000;

export function useStreamLatency(
  enabled: boolean,
  source: LatencySource | undefined,
): LatencySummary | null {
  const [summary, setSummary] = useState<LatencySummary | null>(null);
  const latest = useRef(source);
  latest.current = source;
  const available = enabled && source !== undefined;

  useEffect(() => {
    if (!available) {
      setSummary(null);
      return;
    }
    const tracker = new LatencyTracker();
    const started = performance.now();
    let stopped = false;
    let timer = 0;
    let misses = 0;
    let published = 0;
    let video: HTMLVideoElement | null = null;
    let stopSampler: (() => void) | null = null;

    const syncVideoSampler = () => {
      const next = latest.current?.getVideo() ?? null;
      if (next === video) return;
      stopSampler?.();
      video = next;
      stopSampler = next ? startFrameSampler(next, (frame) => tracker.addViewerFrame(frame)) : null;
    };

    const tick = async () => {
      if (stopped) return;
      syncVideoSampler();
      let reply: LatencyProbeReply | null = null;
      try {
        reply = (await latest.current?.requestProbe(tracker.next)) ?? null;
      } catch {
        reply = null;
      }
      if (stopped) return;
      const now = performance.now();
      if (reply) {
        misses = 0;
        tracker.addProbeReply(reply.probe, reply.receivedMs);
        if (now - published >= PUBLISH_MS) {
          published = now;
          setSummary(tracker.summary(now));
        }
      } else if (++misses === QUIET_AFTER_MISSES) {
        setSummary(null);
      }
      const isSettling = now - started < SETTLE_MS;
      const delay =
        misses >= QUIET_AFTER_MISSES
          ? QUIET_INTERVAL_MS
          : isSettling
            ? SETTLE_INTERVAL_MS
            : INTERVAL_MS;
      timer = window.setTimeout(() => void tick(), delay);
    };
    void tick();

    return () => {
      stopped = true;
      window.clearTimeout(timer);
      stopSampler?.();
    };
  }, [available]);

  return summary;
}
