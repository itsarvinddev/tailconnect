export const ACCEL_LOW_SPEED = 0.25;
export const ACCEL_HIGH_SPEED = 1.6;
export const ACCEL_MAX_GAIN = 2.2;
export const ACCEL_DRAG_MAX_GAIN = 1.4;

const BASE_PEAK_GAIN = 1.8;
const FULL_BOOST_RATIO = 4;

const MIN_DT_MS = 4;
const SPEED_SMOOTHING = 0.6;

export interface AccelOptions {
  stageRatio?: number;
  cap?: number;
}

export function trackpadGain(speedPxPerMs: number, options: AccelOptions = {}): number {
  if (!Number.isFinite(speedPxPerMs) || speedPxPerMs <= ACCEL_LOW_SPEED) return 1;

  const ratio = Number.isFinite(options.stageRatio) ? (options.stageRatio as number) : 1;
  const boost = Math.min(1, Math.max(0, (ratio - 1) / (FULL_BOOST_RATIO - 1)));
  const peak = BASE_PEAK_GAIN + (ACCEL_MAX_GAIN - BASE_PEAK_GAIN) * boost;
  const capOption = options.cap ?? ACCEL_MAX_GAIN;
  const cap = Math.max(1, Math.min(ACCEL_MAX_GAIN, Number.isFinite(capOption) ? capOption : 1));

  const t = Math.min(1, (speedPxPerMs - ACCEL_LOW_SPEED) / (ACCEL_HIGH_SPEED - ACCEL_LOW_SPEED));
  const eased = t * t * (3 - 2 * t);
  return Math.min(cap, 1 + (peak - 1) * eased);
}

export function fingerSpeed(distancePx: number, dtMs: number, previous: number): number {
  const prev = Number.isFinite(previous) && previous > 0 ? previous : 0;
  if (!Number.isFinite(dtMs) || dtMs <= 0 || !Number.isFinite(distancePx)) return prev;
  const instant = Math.abs(distancePx) / Math.max(dtMs, MIN_DT_MS);
  return prev === 0 ? instant : prev + SPEED_SMOOTHING * (instant - prev);
}
