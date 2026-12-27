import type { InputEvent, MouseButton } from '@tailconnect/protocol';
import { ACCEL_DRAG_MAX_GAIN, fingerSpeed, trackpadGain } from './pointerAccel';
import { type Point, toNormalizedPoint } from './zoom';

export type TouchMode = 'trackpad' | 'direct';

export interface TouchCursorState {
  x: number;
  y: number;
  pressed: boolean;
}

export interface TouchControllerOptions {
  send: (ev: InputEvent) => void;
  getContentRect: () => DOMRect;
  getStageRect: () => DOMRect;
  getScale: () => number;
  onZoom: (factor: number, anchor: Point, target: Point) => void;
  onPan: (dx: number, dy: number) => void;
  onCursor: (cursor: TouchCursorState) => void;
  getModifiers: () => string[];
  getHostSize?: () => { width: number; height: number } | null;
  mode?: TouchMode;
  displayId?: string;
}

type Gesture = 'none' | 'pending' | 'move' | 'drag' | 'two-pending' | 'pinch' | 'scroll' | 'pan';

const TAP_MS = 400;
const LONG_PRESS_MS = 480;
const MOVE_SLOP_PX = 10;
const TWO_FINGER_TAP_MS = 350;
const PINCH_LOCK_RATIO = 0.7;
const WHEEL_GAIN = 1.6;
const EDGE_MARGIN_PX = 32;
const EDGE_PAN_SPEED_PX = 14;

function touchPoint(touch: Touch): Point {
  return { x: touch.clientX, y: touch.clientY };
}

function centroid(touches: TouchList): Point {
  let x = 0;
  let y = 0;
  for (let i = 0; i < touches.length; i += 1) {
    x += touches[i].clientX;
    y += touches[i].clientY;
  }
  const n = touches.length || 1;
  return { x: x / n, y: y / n };
}

function spread(touches: TouchList): number {
  if (touches.length < 2) return 0;
  const dx = touches[0].clientX - touches[1].clientX;
  const dy = touches[0].clientY - touches[1].clientY;
  return Math.hypot(dx, dy);
}

export class TouchController {
  private readonly opts: TouchControllerOptions;
  private mode: TouchMode;
  private cursor: TouchCursorState = { x: 0.5, y: 0.5, pressed: false };
  private gesture: Gesture = 'none';
  private startTime = 0;
  private startPoint: Point = { x: 0, y: 0 };
  private lastPoint: Point = { x: 0, y: 0 };
  private lastMoveTime = 0;
  private speed = 0;
  private maxTravel = 0;
  private longPressTimer: ReturnType<typeof setTimeout> | null = null;
  private twoFingerStart = 0;
  private twoFingerTravel = 0;
  private startSpread = 0;
  private lastSpread = 0;
  private lastMid: Point = { x: 0, y: 0 };

  constructor(opts: TouchControllerOptions) {
    this.opts = opts;
    this.mode = opts.mode ?? 'trackpad';
  }

  getMode(): TouchMode {
    return this.mode;
  }

  setMode(mode: TouchMode): void {
    if (mode === this.mode) return;
    this.endDrag();
    this.mode = mode;
  }

  getCursor(): TouchCursorState {
    return this.cursor;
  }

  setCursor(x: number, y: number): void {
    this.cursor = { ...this.cursor, x: clamp01(x), y: clamp01(y) };
    this.opts.onCursor(this.cursor);
  }

  handleTouchStart(event: TouchEvent): void {
    const count = event.touches.length;

    if (count === 1) {
      const point = touchPoint(event.touches[0]);
      this.gesture = 'pending';
      this.startTime = now();
      this.startPoint = point;
      this.lastPoint = point;
      this.lastMoveTime = event.timeStamp;
      this.speed = 0;
      this.maxTravel = 0;
      this.scheduleLongPress();
      return;
    }

    this.clearLongPress();

    if (count === 2) {
      this.endDrag();
      this.gesture = 'two-pending';
      this.twoFingerStart = now();
      this.twoFingerTravel = 0;
      this.startSpread = spread(event.touches);
      this.lastSpread = this.startSpread;
      this.lastMid = centroid(event.touches);
      return;
    }

    this.endDrag();
    this.gesture = 'pan';
    this.lastMid = centroid(event.touches);
  }

  handleTouchMove(event: TouchEvent): void {
    const count = event.touches.length;

    if (
      count === 1 &&
      (this.gesture === 'pending' || this.gesture === 'move' || this.gesture === 'drag')
    ) {
      const point = touchPoint(event.touches[0]);
      this.maxTravel = Math.max(
        this.maxTravel,
        Math.hypot(point.x - this.startPoint.x, point.y - this.startPoint.y),
      );

      if (this.gesture === 'pending' && this.maxTravel > MOVE_SLOP_PX) {
        this.clearLongPress();
        this.gesture = 'move';
      }

      this.speed = fingerSpeed(
        Math.hypot(point.x - this.lastPoint.x, point.y - this.lastPoint.y),
        event.timeStamp - this.lastMoveTime,
        this.speed,
      );
      if (event.timeStamp > this.lastMoveTime) this.lastMoveTime = event.timeStamp;

      if (this.gesture === 'move' || this.gesture === 'drag') {
        this.moveCursorTo(point);
        this.autoPanAtEdges();
      }

      this.lastPoint = point;
      return;
    }

    if (
      count === 2 &&
      (this.gesture === 'two-pending' || this.gesture === 'pinch' || this.gesture === 'scroll')
    ) {
      const mid = centroid(event.touches);
      const currentSpread = spread(event.touches);
      this.twoFingerTravel += Math.hypot(mid.x - this.lastMid.x, mid.y - this.lastMid.y);

      if (this.gesture === 'two-pending') {
        const spreadDelta = Math.abs(currentSpread - this.startSpread);
        if (spreadDelta >= PINCH_LOCK_RATIO * this.twoFingerTravel && spreadDelta > 4) {
          this.gesture = 'pinch';
        } else if (this.twoFingerTravel > MOVE_SLOP_PX) {
          this.gesture = 'scroll';
        }
      }

      if (this.gesture === 'pinch') {
        if (this.lastSpread > 0 && currentSpread > 0) {
          this.opts.onZoom(currentSpread / this.lastSpread, this.lastMid, mid);
        }
      } else if (this.gesture === 'scroll') {
        const dx = (this.lastMid.x - mid.x) * WHEEL_GAIN;
        const dy = (this.lastMid.y - mid.y) * WHEEL_GAIN;
        if (Math.abs(dx) >= 1 || Math.abs(dy) >= 1) {
          this.opts.send({
            kind: 'mouse_wheel',
            display_id: this.opts.displayId ?? 'display-0',
            delta_x: Math.round(dx),
            delta_y: Math.round(dy),
          });
        }
      }

      this.lastMid = mid;
      this.lastSpread = currentSpread;
      return;
    }

    if (count >= 3 && this.gesture === 'pan') {
      const mid = centroid(event.touches);
      this.opts.onPan(mid.x - this.lastMid.x, mid.y - this.lastMid.y);
      this.lastMid = mid;
    }
  }

  handleTouchEnd(event: TouchEvent): void {
    if (event.touches.length > 0) {
      this.clearLongPress();
      this.endDrag();
      this.gesture = 'none';
      return;
    }

    this.clearLongPress();
    const elapsed = now() - this.startTime;

    if (this.gesture === 'pending' && elapsed < TAP_MS && this.maxTravel < MOVE_SLOP_PX) {
      this.click('left');
    } else if (
      this.gesture === 'two-pending' &&
      now() - this.twoFingerStart < TWO_FINGER_TAP_MS &&
      this.twoFingerTravel < MOVE_SLOP_PX * 2
    ) {
      this.click('right');
    }

    this.endDrag();
    this.gesture = 'none';
  }

  handleTouchCancel(): void {
    this.clearLongPress();
    this.endDrag();
    this.gesture = 'none';
  }

  releaseAll(): void {
    this.clearLongPress();
    this.endDrag();
    this.gesture = 'none';
    this.opts.send({ kind: 'release_all' });
  }

  click(button: MouseButton): void {
    this.press(button, true);
    this.press(button, false);
  }

  press(button: MouseButton, pressed: boolean): void {
    this.cursor = { ...this.cursor, pressed };
    this.opts.onCursor(this.cursor);
    this.opts.send({
      kind: 'mouse_button',
      display_id: this.opts.displayId ?? 'display-0',
      x: round4(this.cursor.x),
      y: round4(this.cursor.y),
      button,
      pressed,
      modifiers: this.opts.getModifiers(),
    });
  }

  scroll(dx: number, dy: number): void {
    if (Math.abs(dx) < 1 && Math.abs(dy) < 1) return;
    this.opts.send({
      kind: 'mouse_wheel',
      display_id: this.opts.displayId ?? 'display-0',
      delta_x: Math.round(dx),
      delta_y: Math.round(dy),
    });
  }

  dispose(): void {
    this.clearLongPress();
    this.endDrag();
    this.gesture = 'none';
  }

  private moveCursorTo(point: Point): void {
    const rect = this.opts.getContentRect();
    if (rect.width <= 0 || rect.height <= 0) return;

    if (this.mode === 'direct') {
      const next = toNormalizedPoint(point, rect);
      this.cursor = { ...this.cursor, x: next.x, y: next.y };
    } else {
      const gain = this.accelGain(rect);
      const dx = ((point.x - this.lastPoint.x) * gain) / rect.width;
      const dy = ((point.y - this.lastPoint.y) * gain) / rect.height;
      this.cursor = {
        ...this.cursor,
        x: clamp01(this.cursor.x + dx),
        y: clamp01(this.cursor.y + dy),
      };
    }

    this.opts.onCursor(this.cursor);
    this.opts.send({
      kind: 'mouse_move',
      display_id: this.opts.displayId ?? 'display-0',
      x: round4(this.cursor.x),
      y: round4(this.cursor.y),
    });
  }

  private accelGain(rect: DOMRect): number {
    const host = this.opts.getHostSize?.();
    const stageRatio = host && host.width > 0 ? host.width / rect.width : 1;
    return trackpadGain(this.speed, {
      stageRatio,
      cap: this.gesture === 'drag' ? ACCEL_DRAG_MAX_GAIN : undefined,
    });
  }

  private autoPanAtEdges(): void {
    if (this.mode !== 'trackpad' || this.opts.getScale() <= 1.01) return;

    const stage = this.opts.getStageRect();
    const content = this.opts.getContentRect();
    if (stage.width <= 0 || stage.height <= 0 || content.width <= 0) return;

    const cursorX = content.left + this.cursor.x * content.width;
    const cursorY = content.top + this.cursor.y * content.height;
    const marginX = Math.min(EDGE_MARGIN_PX, stage.width * 0.12);
    const marginY = Math.min(EDGE_MARGIN_PX, stage.height * 0.12);

    let dx = 0;
    let dy = 0;
    if (cursorX < stage.left + marginX) dx = EDGE_PAN_SPEED_PX;
    else if (cursorX > stage.right - marginX) dx = -EDGE_PAN_SPEED_PX;
    if (cursorY < stage.top + marginY) dy = EDGE_PAN_SPEED_PX;
    else if (cursorY > stage.bottom - marginY) dy = -EDGE_PAN_SPEED_PX;

    if (dx !== 0 || dy !== 0) this.opts.onPan(dx, dy);
  }

  private scheduleLongPress(): void {
    this.clearLongPress();
    this.longPressTimer = setTimeout(() => {
      this.longPressTimer = null;
      if (this.gesture !== 'pending') return;
      this.gesture = 'drag';
      this.press('left', true);
    }, LONG_PRESS_MS);
  }

  private clearLongPress(): void {
    if (this.longPressTimer !== null) {
      clearTimeout(this.longPressTimer);
      this.longPressTimer = null;
    }
  }

  private endDrag(): void {
    if (this.cursor.pressed) this.press('left', false);
  }
}

function now(): number {
  return typeof performance !== 'undefined' ? performance.now() : Date.now();
}

function clamp01(value: number): number {
  if (!Number.isFinite(value)) return 0;
  return Math.min(1, Math.max(0, value));
}

function round4(value: number): number {
  return Math.round(value * 10000) / 10000;
}
