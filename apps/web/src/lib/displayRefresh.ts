export type RefreshBucket = 60 | 90 | 120;

export const REFRESH_SAMPLE_INTERVALS = 14;
const REFRESH_120_THRESHOLD_HZ = 110;
const REFRESH_90_THRESHOLD_HZ = 82;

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

export function bucketRefreshHz(hz: number): RefreshBucket {
  if (!Number.isFinite(hz)) return 60;
  if (hz >= REFRESH_120_THRESHOLD_HZ) return 120;
  if (hz >= REFRESH_90_THRESHOLD_HZ) return 90;
  return 60;
}

export function refreshBucketFromTimestamps(timestamps: readonly number[]): RefreshBucket {
  const interval = medianFrameInterval(timestamps);
  return interval ? bucketRefreshHz(1000 / interval) : 60;
}

type FrameScheduler = (cb: (time: number) => void) => unknown;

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

export function measuredViewerRefresh(): RefreshBucket | null {
  return measured;
}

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
