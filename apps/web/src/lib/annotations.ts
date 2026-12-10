import type { AnnotationEvent } from '@tailassist/protocol';

export type AnnotationTool = 'off' | 'laser' | 'pen';

export const ANNOTATION_PALETTE = [
  '#F43F5E', // Rose
  '#F59E0B', // Amber
  '#10B981', // Emerald
  '#38BDF8', // Cyan
  '#A855F7', // Violet
] as const;

export const LASER_TTL_MS = 1400;
const MAX_LASER_POINTS = 28;
const MAX_STROKES = 80;
const MAX_POINTS_PER_STROKE = 600;
const MIN_POINT_DELTA = 0.0015;

export interface NormalizedPoint {
  x: number;
  y: number;
}

export interface LaserPoint extends NormalizedPoint {
  atMs: number;
}

export interface LaserState {
  actorId: string;
  actorName: string;
  color: string;
  points: LaserPoint[];
}

export interface StrokeState {
  id: string;
  actorId: string;
  actorName: string;
  color: string;
  points: NormalizedPoint[];
  closed: boolean;
}

function clamp01(n: number): number {
  if (!Number.isFinite(n)) return 0;
  return Math.min(1, Math.max(0, n));
}

/** Deterministically maps an actor ID onto a crisp high-contrast highlight color. */
export function defaultActorColor(actorId: string): string {
  let hash = 0;
  for (let i = 0; i < actorId.length; i++) {
    hash = (hash * 31 + actorId.charCodeAt(i)) >>> 0;
  }
  return ANNOTATION_PALETTE[hash % ANNOTATION_PALETTE.length];
}

function validColor(color: string | undefined, actorId: string): string {
  if (color && /^#[0-9a-fA-F]{6}$/.test(color)) {
    return color;
  }
  return defaultActorColor(actorId);
}

/**
 * Pure, memory-bounded collaborative state store for live remote-support laser
 * pointers and freehand strokes over normalized [0..1] display coordinates.
 */
export class AnnotationStore {
  private strokes: StrokeState[] = [];
  private lasers = new Map<string, LaserState>();

  getStrokes(): readonly StrokeState[] {
    return this.strokes;
  }

  getLasers(): LaserState[] {
    return Array.from(this.lasers.values());
  }

  hasContent(): boolean {
    return this.strokes.length > 0 || this.lasers.size > 0;
  }

  hasActiveLasers(): boolean {
    return this.lasers.size > 0;
  }

  applyEvent(ev: AnnotationEvent, nowMs = Date.now()): void {
    const actorId = ev.actor_id?.trim() || 'peer';
    const actorName = ev.actor_name?.trim() || actorId;
    const color = validColor(ev.color, actorId);

    switch (ev.kind) {
      case 'laser': {
        const pt: LaserPoint = {
          x: clamp01(ev.x ?? 0),
          y: clamp01(ev.y ?? 0),
          atMs: nowMs,
        };
        const existing = this.lasers.get(actorId);
        if (existing) {
          existing.actorName = actorName;
          existing.color = color;
          existing.points.push(pt);
          if (existing.points.length > MAX_LASER_POINTS) {
            existing.points.splice(0, existing.points.length - MAX_LASER_POINTS);
          }
        } else {
          this.lasers.set(actorId, {
            actorId,
            actorName,
            color,
            points: [pt],
          });
        }
        return;
      }

      case 'stroke_start': {
        const strokeId = ev.stroke_id?.trim();
        if (!strokeId) return;
        const pt = { x: clamp01(ev.x ?? 0), y: clamp01(ev.y ?? 0) };
        this.strokes.push({
          id: strokeId,
          actorId,
          actorName,
          color,
          points: [pt],
          closed: false,
        });
        if (this.strokes.length > MAX_STROKES) {
          this.strokes.splice(0, this.strokes.length - MAX_STROKES);
        }
        return;
      }

      case 'stroke_point': {
        const strokeId = ev.stroke_id?.trim();
        if (!strokeId) return;
        const pt = { x: clamp01(ev.x ?? 0), y: clamp01(ev.y ?? 0) };
        const stroke = this.findStroke(strokeId, actorId);
        if (!stroke || stroke.closed || stroke.points.length >= MAX_POINTS_PER_STROKE) {
          return;
        }
        const prev = stroke.points[stroke.points.length - 1];
        if (
          prev &&
          Math.hypot(pt.x - prev.x, pt.y - prev.y) < MIN_POINT_DELTA &&
          stroke.points.length > 1
        ) {
          return;
        }
        stroke.points.push(pt);
        return;
      }

      case 'stroke_end': {
        const strokeId = ev.stroke_id?.trim();
        if (!strokeId) return;
        const stroke = this.findStroke(strokeId, actorId);
        if (!stroke) return;
        if (typeof ev.x === 'number' && typeof ev.y === 'number') {
          const pt = { x: clamp01(ev.x), y: clamp01(ev.y) };
          const prev = stroke.points[stroke.points.length - 1];
          if (!prev || Math.hypot(pt.x - prev.x, pt.y - prev.y) >= MIN_POINT_DELTA) {
            if (stroke.points.length < MAX_POINTS_PER_STROKE) {
              stroke.points.push(pt);
            }
          }
        }
        stroke.closed = true;
        return;
      }

      case 'undo': {
        for (let i = this.strokes.length - 1; i >= 0; i--) {
          if (this.strokes[i].actorId === actorId) {
            this.strokes.splice(i, 1);
            return;
          }
        }
        return;
      }

      case 'clear': {
        this.strokes = [];
        this.lasers.clear();
        return;
      }
    }
  }

  /**
   * Prunes expired laser points older than LASER_TTL_MS. Returns true while
   * any live laser trails still need frame updates so the render loop sleeps
   * at 0% CPU when idle.
   */
  prune(nowMs = Date.now()): boolean {
    const cutoff = nowMs - LASER_TTL_MS;
    for (const [actorId, laser] of this.lasers) {
      let dropCount = 0;
      while (dropCount < laser.points.length && laser.points[dropCount].atMs < cutoff) {
        dropCount++;
      }
      if (dropCount > 0) {
        laser.points.splice(0, dropCount);
      }
      if (laser.points.length === 0) {
        this.lasers.delete(actorId);
      }
    }
    return this.lasers.size > 0;
  }

  private findStroke(strokeId: string, actorId: string): StrokeState | undefined {
    for (let i = this.strokes.length - 1; i >= 0; i--) {
      const s = this.strokes[i];
      if (s.id === strokeId && s.actorId === actorId) {
        return s;
      }
    }
    return undefined;
  }
}
