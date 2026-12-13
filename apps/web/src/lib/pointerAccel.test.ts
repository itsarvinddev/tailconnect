import { describe, expect, test } from 'bun:test';
import {
  ACCEL_DRAG_MAX_GAIN,
  ACCEL_LOW_SPEED,
  ACCEL_MAX_GAIN,
  fingerSpeed,
  trackpadGain,
} from './pointerAccel';

const RATIOS = [0.5, 1, 2, 4, 10];

describe('trackpadGain', () => {
  test('is exactly 1 at or below the low threshold', () => {
    for (const ratio of RATIOS) {
      for (let v = 0; v <= ACCEL_LOW_SPEED; v += 0.01) {
        expect(trackpadGain(v, { stageRatio: ratio })).toBe(1);
      }
      expect(trackpadGain(ACCEL_LOW_SPEED, { stageRatio: ratio })).toBe(1);
    }
  });

  test('is monotonic in speed, continuous and never above the cap', () => {
    for (const ratio of RATIOS) {
      for (const cap of [undefined, ACCEL_DRAG_MAX_GAIN]) {
        let previous = trackpadGain(0, { stageRatio: ratio, cap });
        for (let i = 1; i <= 600; i += 1) {
          const gain = trackpadGain(i / 100, { stageRatio: ratio, cap });
          expect(gain).toBeGreaterThanOrEqual(previous);
          expect(gain - previous).toBeLessThanOrEqual(0.05);
          expect(gain).toBeLessThanOrEqual(cap ?? ACCEL_MAX_GAIN);
          previous = gain;
        }
      }
    }
  });

  test('fast swipes reach about 2.2 on a small stage and less on a large one', () => {
    expect(trackpadGain(5, { stageRatio: 4 })).toBeCloseTo(ACCEL_MAX_GAIN, 5);
    const tablet = trackpadGain(5, { stageRatio: 1 });
    expect(tablet).toBeGreaterThan(1.5);
    expect(tablet).toBeLessThan(ACCEL_MAX_GAIN);
  });

  test('the drag cap holds', () => {
    expect(trackpadGain(5, { stageRatio: 10, cap: ACCEL_DRAG_MAX_GAIN })).toBe(ACCEL_DRAG_MAX_GAIN);
  });

  test('bad inputs give a gain of 1', () => {
    expect(trackpadGain(Number.NaN)).toBe(1);
    expect(trackpadGain(-3)).toBe(1);
    expect(trackpadGain(Number.POSITIVE_INFINITY)).toBe(1);
  });
});

describe('fingerSpeed', () => {
  test('is stable for zero, negative and missing time deltas', () => {
    expect(fingerSpeed(40, 0, 0)).toBe(0);
    expect(fingerSpeed(40, 0, 0.7)).toBe(0.7);
    expect(fingerSpeed(40, -5, 0.7)).toBe(0.7);
    expect(fingerSpeed(40, Number.NaN, 0.7)).toBe(0.7);
    expect(Number.isFinite(trackpadGain(fingerSpeed(40, 0, 0)))).toBe(true);
  });

  test('measures px per ms independent of event rate', () => {
    // 1 px/ms at 60 Hz and at 240 Hz settles on the same estimate.
    let slow = 0;
    let fast = 0;
    for (let i = 0; i < 20; i += 1) slow = fingerSpeed(16, 16, slow);
    for (let i = 0; i < 80; i += 1) fast = fingerSpeed(4, 4, fast);
    expect(slow).toBeCloseTo(1, 5);
    expect(fast).toBeCloseTo(1, 5);
  });
});
