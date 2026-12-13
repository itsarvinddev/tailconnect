/**
 * Pointer acceleration for touch trackpad mode.
 *
 * Slow finger movement maps 1:1 so precise positioning is unchanged; faster
 * swipes ramp smoothly towards a peak gain so a phone can cross a large host
 * screen in one stroke. The peak grows a little when the stage is small
 * relative to the host display.
 */

/** Below this finger speed (CSS px per ms) the gain is exactly 1. */
export const ACCEL_LOW_SPEED = 0.25;
/** At or above this finger speed the gain reaches its peak. */
export const ACCEL_HIGH_SPEED = 1.6;
/** Absolute ceiling for any gain. */
export const ACCEL_MAX_GAIN = 2.2;
/** Ceiling while a long-press drag holds a button. */
export const ACCEL_DRAG_MAX_GAIN = 1.4;

const BASE_PEAK_GAIN = 1.8;
/** Host-pixels-per-stage-pixel ratio at which the size boost is complete. */
const FULL_BOOST_RATIO = 4;

const MIN_DT_MS = 4;
const SPEED_SMOOTHING = 0.6;

export interface AccelOptions {
  /**
   * Host display width divided by the on-screen stage width. Values at or
   * below 1 (a large tablet stage) get no extra help.
   */
  stageRatio?: number;
  /** Upper bound for the returned gain; defaults to {@link ACCEL_MAX_GAIN}. */
  cap?: number;
}

/** Gain to apply to one trackpad movement step at the given finger speed. */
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

/**
 * Smoothed finger speed in CSS px per ms. A zero, negative or missing time
 * delta (coalesced events) keeps the previous estimate.
 */
export function fingerSpeed(distancePx: number, dtMs: number, previous: number): number {
  const prev = Number.isFinite(previous) && previous > 0 ? previous : 0;
  if (!Number.isFinite(dtMs) || dtMs <= 0 || !Number.isFinite(distancePx)) return prev;
  const instant = Math.abs(distancePx) / Math.max(dtMs, MIN_DT_MS);
  return prev === 0 ? instant : prev + SPEED_SMOOTHING * (instant - prev);
}
