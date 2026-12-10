import { useCallback, useEffect, useRef } from 'react';
import { t } from '../../lib/i18n';

export interface MouseDockProps {
  onPress: (button: 'left' | 'right', pressed: boolean) => void;
  onScroll: (dx: number, dy: number) => void;
  onMiddleClick: () => void;
}

const WHEEL_GAIN = 2;
const TAP_SLOP_PX = 6;
const TAP_MS = 300;
const INERTIA_DECAY = 0.92;
const INERTIA_MIN_SPEED = 0.5;

export function MouseDock({ onPress, onScroll, onMiddleClick }: MouseDockProps) {
  const wheelRef = useRef<HTMLDivElement | null>(null);
  const dragRef = useRef<{
    pointerId: number;
    startY: number;
    lastY: number;
    startTime: number;
    travel: number;
    velocity: number;
  } | null>(null);
  const inertiaRef = useRef<number | null>(null);

  const stopInertia = useCallback(() => {
    if (inertiaRef.current !== null) {
      window.cancelAnimationFrame(inertiaRef.current);
      inertiaRef.current = null;
    }
  }, []);

  useEffect(() => stopInertia, [stopInertia]);

  const runInertia = useCallback(
    (velocity: number) => {
      let v = velocity;
      const step = () => {
        if (Math.abs(v) < INERTIA_MIN_SPEED) {
          inertiaRef.current = null;
          return;
        }
        onScroll(0, v);
        v *= INERTIA_DECAY;
        inertiaRef.current = window.requestAnimationFrame(step);
      };
      inertiaRef.current = window.requestAnimationFrame(step);
    },
    [onScroll],
  );

  const handleWheelDown = (event: React.PointerEvent<HTMLDivElement>) => {
    event.preventDefault();
    stopInertia();
    try {
      event.currentTarget.setPointerCapture(event.pointerId);
    } catch {
      // ignore
    }
    dragRef.current = {
      pointerId: event.pointerId,
      startY: event.clientY,
      lastY: event.clientY,
      startTime: performance.now(),
      travel: 0,
      velocity: 0,
    };
  };

  const handleWheelMove = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    const dy = (drag.lastY - event.clientY) * WHEEL_GAIN;
    drag.lastY = event.clientY;
    drag.travel += Math.abs(dy);
    if (Math.abs(dy) >= 1) {
      drag.velocity = dy;
      onScroll(0, dy);
    }
  };

  const handleWheelUp = (event: React.PointerEvent<HTMLDivElement>) => {
    const drag = dragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    dragRef.current = null;
    try {
      if (event.currentTarget.hasPointerCapture(event.pointerId)) {
        event.currentTarget.releasePointerCapture(event.pointerId);
      }
    } catch {
      // ignore
    }

    const elapsed = performance.now() - drag.startTime;
    if (drag.travel < TAP_SLOP_PX * WHEEL_GAIN && elapsed < TAP_MS) {
      onMiddleClick();
      return;
    }
    runInertia(drag.velocity);
  };

  const bindButton = (button: 'left' | 'right') => ({
    onPointerDown: (event: React.PointerEvent<HTMLButtonElement>) => {
      event.preventDefault();
      try {
        event.currentTarget.setPointerCapture(event.pointerId);
      } catch {
        // ignore
      }
      onPress(button, true);
    },
    onPointerUp: (event: React.PointerEvent<HTMLButtonElement>) => {
      try {
        if (event.currentTarget.hasPointerCapture(event.pointerId)) {
          event.currentTarget.releasePointerCapture(event.pointerId);
        }
      } catch {
        // ignore
      }
      onPress(button, false);
    },
    onPointerCancel: () => onPress(button, false),
    onLostPointerCapture: () => onPress(button, false),
  });

  return (
    <div
      data-touch-ui="true"
      className="ta-dock-shadow absolute bottom-3 left-1/2 z-30 flex -translate-x-1/2 items-end gap-2 rounded-lg border border-line-strong bg-dock px-2.5 py-2 backdrop-blur-md"
    >
      <button
        type="button"
        aria-label={t('touch.dock.left')}
        className="flex h-12 w-12 items-center justify-center rounded-md border border-line-strong bg-surface text-xs font-semibold text-ink active:border-accent active:bg-accent-soft"
        {...bindButton('left')}
      >
        L
      </button>

      <div
        ref={wheelRef}
        role="slider"
        tabIndex={-1}
        aria-label={t('touch.dock.wheel')}
        aria-valuemin={-100}
        aria-valuemax={100}
        aria-valuenow={0}
        onPointerDown={handleWheelDown}
        onPointerMove={handleWheelMove}
        onPointerUp={handleWheelUp}
        onPointerCancel={() => {
          dragRef.current = null;
        }}
        className="flex h-16 w-9 touch-none items-center justify-center rounded-md border border-line-strong bg-surface"
      >
        <span className="h-9 w-1.5 rounded-full bg-ink-3" />
      </div>

      <button
        type="button"
        aria-label={t('touch.dock.right')}
        className="flex h-12 w-12 items-center justify-center rounded-md border border-line-strong bg-surface text-xs font-semibold text-ink active:border-accent active:bg-accent-soft"
        {...bindButton('right')}
      >
        R
      </button>
    </div>
  );
}
