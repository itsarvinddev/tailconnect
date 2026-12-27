import type { WindowProbeResponse } from '@tailconnect/protocol';

export const DRAG_MOVE_INTERVAL_MS = 16;
export const PROBE_INTERVAL_MS = 130;
export const PROBE_DISTANCE_PX = 12;
export const PROBE_FLOOR_MS = 100;
export const PROBE_FRESH_MS = 300;
export const PROBE_TIMEOUT_MS = 300;

export interface DragTracker {
  lastMoveAt: number;
  lastProbeAt: number;
  lastProbeX: number;
  lastProbeY: number;
  probing: boolean;
  result: WindowProbeResponse | null;
  resultAt: number;
}

export function createDragTracker(): DragTracker {
  return {
    lastMoveAt: Number.NEGATIVE_INFINITY,
    lastProbeAt: Number.NEGATIVE_INFINITY,
    lastProbeX: Number.NaN,
    lastProbeY: Number.NaN,
    probing: false,
    result: null,
    resultAt: Number.NEGATIVE_INFINITY,
  };
}

export function takeMoveSlot(tracker: DragTracker, now: number): boolean {
  if (now - tracker.lastMoveAt < DRAG_MOVE_INTERVAL_MS) return false;
  tracker.lastMoveAt = now;
  return true;
}

export function takeProbeSlot(tracker: DragTracker, now: number, x: number, y: number): boolean {
  if (tracker.probing) return false;
  const elapsed = now - tracker.lastProbeAt;
  const moved = Number.isNaN(tracker.lastProbeX)
    ? Number.POSITIVE_INFINITY
    : Math.hypot(x - tracker.lastProbeX, y - tracker.lastProbeY);
  const due =
    elapsed >= PROBE_INTERVAL_MS || (moved >= PROBE_DISTANCE_PX && elapsed >= PROBE_FLOOR_MS);
  if (!due) return false;
  tracker.probing = true;
  tracker.lastProbeAt = now;
  tracker.lastProbeX = x;
  tracker.lastProbeY = y;
  return true;
}

export function recordProbe(
  tracker: DragTracker,
  result: WindowProbeResponse | null,
  now: number,
): void {
  tracker.probing = false;
  tracker.result = result;
  tracker.resultAt = now;
}

export type WindowDropDecision = 'window' | 'desktop' | 'default' | 'reprobe';

export function decideWindowDrop(
  tracker: DragTracker,
  now: number,
  allowReprobe: boolean,
): WindowDropDecision {
  const fresh = tracker.result !== null && now - tracker.resultAt <= PROBE_FRESH_MS;
  if (!fresh && allowReprobe) return 'reprobe';
  if (!fresh || !tracker.result) return 'default';
  if (tracker.result.kind === 'app') return 'window';
  if (tracker.result.kind === 'desktop') return 'desktop';
  return 'default';
}

export interface WindowDropChoice {
  decision: Exclude<WindowDropDecision, 'reprobe'>;
  x: number;
  y: number;
  label: string;
}
