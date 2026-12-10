import type { AnnotationEvent, RemoteCursorEvent } from '@tailassist/protocol';
import { type PointerEvent, type RefObject, useCallback, useEffect, useRef } from 'react';
import {
  type AnnotationStore,
  type AnnotationTool,
  defaultActorColor,
  LASER_TTL_MS,
} from '../../lib/annotations';
import { contentRect, toNormalizedPoint } from '../../lib/zoom';

export interface LiveRemoteCursor extends RemoteCursorEvent {
  receivedAtMs: number;
}

const REMOTE_CURSOR_TTL_MS = 1500;

export interface AnnotationCanvasProps {
  stageRef: RefObject<HTMLElement | null>;
  videoRef: RefObject<HTMLVideoElement | null>;
  fitMode: 'fit' | 'native';
  store: AnnotationStore;
  /** Live named virtual remote cursors (rendered ONLY when simultaneous dual-cursor mode is active). */
  remoteCursors?: Map<string, LiveRemoteCursor>;
  /** Optional imperative redraw handle so 60Hz cursor updates never re-render parent React trees. */
  redrawRef?: { current: (() => void) | null };
  /** Incremented whenever a remote annotation event updates. */
  revision: number;
  tool: AnnotationTool;
  color: string;
  selfActorId: string;
  selfActorName: string;
  onEmit: (ev: AnnotationEvent) => void;
}

/**
 * HiDPI collaborative screen annotation & laser pointer overlay aligned
 * pixel-for-pixel with the rendered `<video>` contentRect. Stays completely
 * `pointer-events-none` when `tool === 'off'` so remote HID control and touch
 * gestures pass straight through without overhead.
 */
export function AnnotationCanvas({
  stageRef,
  videoRef,
  fitMode,
  store,
  remoteCursors,
  redrawRef,
  revision,
  tool,
  color,
  selfActorId,
  selfActorName,
  onEmit,
}: AnnotationCanvasProps) {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const rafRef = useRef<number | null>(null);
  const drawingStrokeIdRef = useRef<string | null>(null);
  const lastLaserEmitRef = useRef<number>(0);

  const getVideoRectRelativeToCanvas = useCallback((): {
    left: number;
    top: number;
    width: number;
    height: number;
    clientRect: DOMRect;
  } | null => {
    const canvas = canvasRef.current;
    const stage = stageRef.current;
    const video = videoRef.current;
    if (!canvas || !stage) return null;

    const canvasBox = canvas.getBoundingClientRect();
    const targetEl: HTMLElement = video ?? stage;
    const videoW = video?.videoWidth ?? 0;
    const videoH = video?.videoHeight ?? 0;
    const clientRect = contentRect(targetEl, fitMode, videoW, videoH);
    if (clientRect.width <= 0 || clientRect.height <= 0) return null;

    return {
      left: clientRect.left - canvasBox.left,
      top: clientRect.top - canvasBox.top,
      width: clientRect.width,
      height: clientRect.height,
      clientRect,
    };
  }, [stageRef, videoRef, fitMode]);

  const drawFrame = useCallback(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;

    const dpr = window.devicePixelRatio || 1;
    const cssW = canvas.clientWidth;
    const cssH = canvas.clientHeight;
    if (cssW <= 0 || cssH <= 0) return;

    const targetW = Math.round(cssW * dpr);
    const targetH = Math.round(cssH * dpr);
    if (canvas.width !== targetW || canvas.height !== targetH) {
      canvas.width = targetW;
      canvas.height = targetH;
    }

    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, cssW, cssH);

    const now = Date.now();
    const hasLiveLasers = store.prune(now);
    const rect = getVideoRectRelativeToCanvas();
    if (!rect) return;

    const toPx = (nx: number, ny: number) => ({
      x: rect.left + nx * rect.width,
      y: rect.top + ny * rect.height,
    });

    // 1. Freehand strokes (contrast halo + luminous core stroke)
    for (const stroke of store.getStrokes()) {
      if (stroke.points.length === 0) continue;
      ctx.save();
      ctx.lineCap = 'round';
      ctx.lineJoin = 'round';

      const tracePath = () => {
        ctx.beginPath();
        const first = toPx(stroke.points[0].x, stroke.points[0].y);
        ctx.moveTo(first.x, first.y);
        if (stroke.points.length === 1) {
          ctx.lineTo(first.x + 0.1, first.y + 0.1);
          return;
        }
        for (let i = 1; i < stroke.points.length; i++) {
          const p = toPx(stroke.points[i].x, stroke.points[i].y);
          ctx.lineTo(p.x, p.y);
        }
      };

      // Subtle dark outline for legibility on white documents
      tracePath();
      ctx.strokeStyle = 'rgba(0, 0, 0, 0.45)';
      ctx.lineWidth = 6;
      ctx.stroke();

      // Primary highlight stroke
      tracePath();
      ctx.strokeStyle = stroke.color;
      ctx.lineWidth = 3.2;
      ctx.stroke();
      ctx.restore();
    }

    // 2. Live fading laser pointers + actor badges
    for (const laser of store.getLasers()) {
      if (laser.points.length === 0) continue;
      ctx.save();
      ctx.lineCap = 'round';
      ctx.lineJoin = 'round';

      // Fading comet trail
      for (let i = 1; i < laser.points.length; i++) {
        const a = laser.points[i - 1];
        const b = laser.points[i];
        const age = Math.max(0, now - b.atMs);
        const alpha = Math.max(0, 1 - age / LASER_TTL_MS);
        if (alpha <= 0.02) continue;

        const pa = toPx(a.x, a.y);
        const pb = toPx(b.x, b.y);
        ctx.beginPath();
        ctx.moveTo(pa.x, pa.y);
        ctx.lineTo(pb.x, pb.y);
        ctx.globalAlpha = alpha * 0.72;
        ctx.strokeStyle = laser.color;
        ctx.lineWidth = 2 + alpha * 4;
        ctx.stroke();
      }

      // Luminous laser head + actor pill
      const head = laser.points[laser.points.length - 1];
      const headAge = Math.max(0, now - head.atMs);
      const headAlpha = Math.max(0, 1 - headAge / LASER_TTL_MS);
      if (headAlpha > 0.02) {
        const p = toPx(head.x, head.y);
        ctx.globalAlpha = headAlpha * 0.32;
        ctx.fillStyle = laser.color;
        ctx.beginPath();
        ctx.arc(p.x, p.y, 13, 0, Math.PI * 2);
        ctx.fill();

        ctx.globalAlpha = headAlpha;
        ctx.fillStyle = laser.color;
        ctx.beginPath();
        ctx.arc(p.x, p.y, 5.5, 0, Math.PI * 2);
        ctx.fill();

        ctx.fillStyle = '#FFFFFF';
        ctx.beginPath();
        ctx.arc(p.x, p.y, 2.2, 0, Math.PI * 2);
        ctx.fill();

        // Compact actor pill beside laser tip
        const label = laser.actorName.slice(0, 20);
        ctx.font = '600 11px Inter, system-ui, sans-serif';
        const textW = ctx.measureText(label).width;
        const padX = 6;
        const pillW = textW + padX * 2;
        const pillH = 19;
        const pillX = Math.min(cssW - pillW - 6, p.x + 12);
        const pillY = Math.max(6, p.y - pillH / 2);

        ctx.globalAlpha = headAlpha * 0.92;
        ctx.fillStyle = 'rgba(13, 15, 20, 0.86)';
        ctx.beginPath();
        ctx.roundRect(pillX, pillY, pillW, pillH, 5);
        ctx.fill();
        ctx.strokeStyle = laser.color;
        ctx.lineWidth = 1;
        ctx.stroke();

        ctx.fillStyle = '#F3F5F9';
        ctx.textBaseline = 'middle';
        ctx.fillText(label, pillX + padX, pillY + pillH / 2 + 0.5);
      }
      ctx.restore();
    }

    // 3. Named virtual remote cursors (rendered ONLY during simultaneous dual-cursor control)
    let hasLiveCursors = false;
    if (remoteCursors && remoteCursors.size > 0) {
      for (const [actorId, cur] of remoteCursors.entries()) {
        const age = now - cur.receivedAtMs;
        if (!cur.visible || !cur.dual_mode || age > REMOTE_CURSOR_TTL_MS) {
          remoteCursors.delete(actorId);
          continue;
        }
        hasLiveCursors = true;
        const p = toPx(cur.x, cur.y);
        const curColor = cur.color || defaultActorColor(actorId);
        const fadeAlpha =
          age > REMOTE_CURSOR_TTL_MS - 600 ? Math.max(0, (REMOTE_CURSOR_TTL_MS - age) / 600) : 1;

        ctx.save();
        ctx.globalAlpha = fadeAlpha;

        if (cur.clicking) {
          ctx.fillStyle = curColor;
          ctx.globalAlpha = fadeAlpha * 0.28;
          ctx.beginPath();
          ctx.arc(p.x, p.y, 15, 0, Math.PI * 2);
          ctx.fill();
          ctx.globalAlpha = fadeAlpha * 0.85;
          ctx.strokeStyle = curColor;
          ctx.lineWidth = 1.75;
          ctx.stroke();
          ctx.globalAlpha = fadeAlpha;
        }

        // Crisp vector mouse pointer arrow
        ctx.beginPath();
        ctx.moveTo(p.x, p.y);
        ctx.lineTo(p.x, p.y + 18);
        ctx.lineTo(p.x + 4.8, p.y + 13.8);
        ctx.lineTo(p.x + 8.5, p.y + 20.5);
        ctx.lineTo(p.x + 11.2, p.y + 19.0);
        ctx.lineTo(p.x + 7.5, p.y + 12.6);
        ctx.lineTo(p.x + 13.4, p.y + 12.2);
        ctx.closePath();
        ctx.fillStyle = curColor;
        ctx.fill();
        ctx.strokeStyle = '#FFFFFF';
        ctx.lineWidth = 1.6;
        ctx.stroke();

        // Compact named cursor pill
        const label = (cur.actor_name || actorId).slice(0, 22);
        ctx.font = '600 11px Inter, system-ui, sans-serif';
        const textW = ctx.measureText(label).width;
        const padX = 6;
        const pillW = textW + padX * 2;
        const pillH = 20;
        const pillX = Math.min(Math.max(6, p.x + 14), cssW - pillW - 6);
        const pillY = Math.min(Math.max(6, p.y + 14), cssH - pillH - 6);

        ctx.fillStyle = 'rgba(13, 15, 20, 0.9)';
        ctx.beginPath();
        ctx.roundRect(pillX, pillY, pillW, pillH, 6);
        ctx.fill();
        ctx.strokeStyle = curColor;
        ctx.lineWidth = 1.2;
        ctx.stroke();

        ctx.fillStyle = '#F3F5F9';
        ctx.textBaseline = 'middle';
        ctx.fillText(label, pillX + padX, pillY + pillH / 2 + 0.5);
        ctx.restore();
      }
    }

    if (hasLiveLasers || hasLiveCursors) {
      rafRef.current = window.requestAnimationFrame(drawFrame);
    } else {
      rafRef.current = null;
    }
  }, [getVideoRectRelativeToCanvas, store, remoteCursors]);

  const scheduleDraw = useCallback(() => {
    if (rafRef.current !== null) return;
    rafRef.current = window.requestAnimationFrame(drawFrame);
  }, [drawFrame]);

  useEffect(() => {
    if (!redrawRef) return;
    redrawRef.current = scheduleDraw;
    return () => {
      if (redrawRef.current === scheduleDraw) {
        redrawRef.current = null;
      }
    };
  }, [redrawRef, scheduleDraw]);

  // Re-render whenever remote annotations arrive or container resizes.
  // biome-ignore lint/correctness/useExhaustiveDependencies: revision triggers redraw for mutable AnnotationStore
  useEffect(() => {
    scheduleDraw();
  }, [revision, fitMode, scheduleDraw]);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas || typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(() => scheduleDraw());
    ro.observe(canvas);
    return () => {
      ro.disconnect();
      if (rafRef.current !== null) {
        window.cancelAnimationFrame(rafRef.current);
        rafRef.current = null;
      }
    };
  }, [scheduleDraw]);

  const emitNormalized = (ev: AnnotationEvent) => {
    store.applyEvent({
      ...ev,
      actor_id: selfActorId,
      actor_name: selfActorName,
      color,
    });
    scheduleDraw();
    onEmit({ ...ev, color });
  };

  const clientToVideoPoint = (e: PointerEvent<HTMLCanvasElement>) => {
    const rect = getVideoRectRelativeToCanvas();
    if (!rect) return null;
    return toNormalizedPoint({ x: e.clientX, y: e.clientY }, rect.clientRect);
  };

  const handlePointerDown = (e: PointerEvent<HTMLCanvasElement>) => {
    if (tool === 'off') return;
    // Block ALL mouse buttons (left, right, middle, back/forward) from reaching
    // the remote control stage while Laser or Draw mode is active.
    e.preventDefault();
    e.stopPropagation();
    if (e.button !== 0) return;
    const pt = clientToVideoPoint(e);
    if (!pt) return;
    try {
      e.currentTarget.setPointerCapture(e.pointerId);
    } catch {
      // ignore synthetic events
    }

    if (tool === 'laser') {
      lastLaserEmitRef.current = performance.now();
      emitNormalized({ kind: 'laser', x: pt.x, y: pt.y });
    } else if (tool === 'pen') {
      const strokeId = `st_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 6)}`;
      drawingStrokeIdRef.current = strokeId;
      emitNormalized({ kind: 'stroke_start', stroke_id: strokeId, x: pt.x, y: pt.y });
    }
  };

  const handlePointerMove = (e: PointerEvent<HTMLCanvasElement>) => {
    if (tool === 'off') return;
    e.preventDefault();
    e.stopPropagation();
    const pt = clientToVideoPoint(e);
    if (!pt) return;

    if (tool === 'laser' && (e.buttons & 1) !== 0) {
      const now = performance.now();
      if (now - lastLaserEmitRef.current < 28) return;
      lastLaserEmitRef.current = now;
      emitNormalized({ kind: 'laser', x: pt.x, y: pt.y });
    } else if (tool === 'pen' && drawingStrokeIdRef.current) {
      emitNormalized({
        kind: 'stroke_point',
        stroke_id: drawingStrokeIdRef.current,
        x: pt.x,
        y: pt.y,
      });
    }
  };

  const finishStroke = (e: PointerEvent<HTMLCanvasElement>) => {
    if (tool === 'off') return;
    e.preventDefault();
    e.stopPropagation();
    if (tool === 'pen' && drawingStrokeIdRef.current) {
      const pt = clientToVideoPoint(e);
      emitNormalized({
        kind: 'stroke_end',
        stroke_id: drawingStrokeIdRef.current,
        ...(pt ? { x: pt.x, y: pt.y } : {}),
      });
      drawingStrokeIdRef.current = null;
    }
  };

  return (
    <canvas
      ref={canvasRef}
      data-touch-ui={tool !== 'off' ? 'true' : undefined}
      aria-hidden={tool === 'off'}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={finishStroke}
      onPointerCancel={finishStroke}
      onWheel={(e) => {
        if (tool !== 'off') {
          e.preventDefault();
          e.stopPropagation();
        }
      }}
      onContextMenu={(e) => {
        if (tool !== 'off') {
          e.preventDefault();
          e.stopPropagation();
        }
      }}
      className={`absolute inset-0 z-10 h-full w-full ${
        tool === 'off'
          ? 'pointer-events-none'
          : tool === 'laser'
            ? 'pointer-events-auto cursor-crosshair touch-none'
            : 'pointer-events-auto cursor-cell touch-none'
      }`}
    />
  );
}
