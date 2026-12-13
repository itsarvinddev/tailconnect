/** Display refresh buckets the host's adaptive ladder understands. */
export type RefreshBucket = 60 | 90 | 120;

/** Number of frame intervals sampled; the median rejects one-off stalls. */
export const REFRESH_SAMPLE_INTERVALS = 14;

/** Median of the positive gaps between successive frame timestamps (ms). */
export function medianFrameInterval(timestamps: readonly number[]): number | null {
  const gaps: number[] = [];
  for (let i = 1; i < timestamps.length; i++) {
    const gap = timestamps[i] - timestamps[i - 1];
    if (Number.isFinite(gap) && gap > 0) gaps.push(gap);
  }
  if (gaps.length === 0) return null;
  gaps.sort((a, b) => a - b);
  const mid = gaps.length >> 1;
  return gaps.length % 2 === 1 ? gaps[mid] : (gaps[mid - 1] + gaps[mid]) / 2;
}

/** Buckets a refresh rate: >= 110 Hz -> 120, >= 82 Hz -> 90, otherwise 60. */
export function bucketRefreshHz(hz: number): RefreshBucket {
  if (!Number.isFinite(hz)) return 60;
  if (hz >= 110) return 120;
  if (hz >= 82) return 90;
  return 60;
}

/** Buckets the refresh rate implied by a run of frame timestamps. */
export function refreshBucketFromTimestamps(timestamps: readonly number[]): RefreshBucket {
  const interval = medianFrameInterval(timestamps);
  return interval ? bucketRefreshHz(1000 / interval) : 60;
}

type FrameScheduler = (cb: (time: number) => void) => unknown;

/** Samples `intervals` animation-frame gaps and resolves with the bucket. */
export function measureRefreshBucket(
  schedule: FrameScheduler,
  intervals = REFRESH_SAMPLE_INTERVALS,
): Promise<RefreshBucket> {
  return new Promise((resolve) => {
    const stamps: number[] = [];
    const tick = (time: number) => {
      stamps.push(time);
      if (stamps.length > intervals) {
        resolve(refreshBucketFromTimestamps(stamps));
        return;
      }
      schedule(tick);
    };
    schedule(tick);
  });
}

let measured: RefreshBucket | null = null;
let measuring: Promise<RefreshBucket | null> | null = null;

/** The bucket measured earlier in this page session, if any. */
export function measuredViewerRefresh(): RefreshBucket | null {
  return measured;
}

/** Measures this display's refresh bucket once per page session. */
export function measureViewerRefreshOnce(): Promise<RefreshBucket | null> {
  if (measured) return Promise.resolve(measured);
  if (measuring) return measuring;
  if (typeof requestAnimationFrame !== 'function') return Promise.resolve(null);
  measuring = measureRefreshBucket((cb) => requestAnimationFrame(cb)).then((bucket) => {
    measured = bucket;
    return bucket;
  });
  return measuring;
}
