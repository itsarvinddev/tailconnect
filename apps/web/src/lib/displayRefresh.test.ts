import { describe, expect, test } from 'bun:test';
import {
  bucketRefreshHz,
  measureRefreshBucket,
  medianFrameInterval,
  REFRESH_SAMPLE_INTERVALS,
  refreshBucketFromTimestamps,
} from './displayRefresh';

function frames(intervalMs: number, count = REFRESH_SAMPLE_INTERVALS + 1, start = 1000): number[] {
  return Array.from({ length: count }, (_, i) => start + i * intervalMs);
}

describe('bucketRefreshHz', () => {
  test('maps rates onto 60/90/120 buckets', () => {
    expect(bucketRefreshHz(59.94)).toBe(60);
    expect(bucketRefreshHz(75)).toBe(60);
    expect(bucketRefreshHz(81.9)).toBe(60);
    expect(bucketRefreshHz(82)).toBe(90);
    expect(bucketRefreshHz(100)).toBe(90);
    expect(bucketRefreshHz(109.9)).toBe(90);
    expect(bucketRefreshHz(110)).toBe(120);
    expect(bucketRefreshHz(144)).toBe(120);
    expect(bucketRefreshHz(240)).toBe(120);
  });

  test('treats unusable rates as 60', () => {
    expect(bucketRefreshHz(0)).toBe(60);
    expect(bucketRefreshHz(Number.NaN)).toBe(60);
    expect(bucketRefreshHz(Number.POSITIVE_INFINITY)).toBe(60);
  });
});

describe('medianFrameInterval', () => {
  test('returns the middle gap for an odd count', () => {
    expect(medianFrameInterval([0, 10, 30, 31])).toBe(10);
  });

  test('averages the two middle gaps for an even count', () => {
    expect(medianFrameInterval([0, 8, 18, 30, 44])).toBe(11);
  });

  test('ignores stalls and non-increasing stamps', () => {
    const stamps = frames(1000 / 120);
    stamps.splice(5, 0, stamps[4]);
    stamps.push(stamps[stamps.length - 1] + 250);
    expect(medianFrameInterval(stamps)).toBeCloseTo(1000 / 120, 5);
  });

  test('returns null without at least one positive gap', () => {
    expect(medianFrameInterval([])).toBeNull();
    expect(medianFrameInterval([5])).toBeNull();
    expect(medianFrameInterval([5, 5])).toBeNull();
  });
});

describe('refreshBucketFromTimestamps', () => {
  test('buckets common display rates', () => {
    expect(refreshBucketFromTimestamps(frames(1000 / 60))).toBe(60);
    expect(refreshBucketFromTimestamps(frames(1000 / 90))).toBe(90);
    expect(refreshBucketFromTimestamps(frames(1000 / 120))).toBe(120);
    expect(refreshBucketFromTimestamps(frames(1000 / 144))).toBe(120);
  });

  test('a few dropped frames do not lower the bucket', () => {
    const stamps = frames(1000 / 120);
    stamps[3] += 8;
    stamps[9] += 8;
    expect(refreshBucketFromTimestamps(stamps)).toBe(120);
  });

  test('falls back to 60 with no usable samples', () => {
    expect(refreshBucketFromTimestamps([])).toBe(60);
  });
});

describe('measureRefreshBucket', () => {
  test('samples the requested number of intervals from the injected scheduler', async () => {
    const stamps = frames(1000 / 90);
    let calls = 0;
    const schedule = (cb: (time: number) => void) => {
      const t = stamps[calls++];
      queueMicrotask(() => cb(t));
    };
    await expect(measureRefreshBucket(schedule)).resolves.toBe(90);
    expect(calls).toBe(REFRESH_SAMPLE_INTERVALS + 1);
  });
});
