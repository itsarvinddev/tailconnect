import { useEffect, useRef } from 'react';

export interface TouchCursorProps {
  /** Cursor position in pixels, relative to the stage's top-left corner. */
  left: number;
  top: number;
  /** Rendered edge length in pixels; grows with the zoom level. */
  size: number;
  /** True while a button is held — renders the press ring. */
  pressed: boolean;
  visible: boolean;
}

const HOTSPOT_X = 4;
const HOTSPOT_Y = 2;
const VIEWBOX = 24;

/**
 * Local cursor drawn over the remote picture for touch input.
 *
 * It is a transform-only element (`translate3d` + `will-change`) so moving it
 * never invalidates layout, and it is `pointer-events-none` so it can never
 * swallow a gesture.
 */
export function TouchCursor({ left, top, size, pressed, visible }: TouchCursorProps) {
  const ringRef = useRef<HTMLSpanElement | null>(null);

  useEffect(() => {
    const ring = ringRef.current;
    if (!ring) return;
    if (pressed) {
      ring.style.opacity = '0.55';
      ring.style.transform = 'translate(-50%, -50%) scale(1)';
    } else {
      ring.style.opacity = '0';
      ring.style.transform = 'translate(-50%, -50%) scale(0.6)';
    }
  }, [pressed]);

  if (!visible) return null;

  const scale = size / VIEWBOX;
  const offsetX = -HOTSPOT_X * scale;
  const offsetY = -HOTSPOT_Y * scale;

  return (
    <div
      aria-hidden="true"
      className="pointer-events-none absolute top-0 left-0 z-20"
      style={{
        transform: `translate3d(${(left + offsetX).toFixed(1)}px, ${(top + offsetY).toFixed(1)}px, 0)`,
        willChange: 'transform',
      }}
    >
      <span
        ref={ringRef}
        className="absolute top-0 left-0 block rounded-full border-2 border-sky-400 transition-[opacity,transform] duration-100"
        style={{
          width: size * 1.6,
          height: size * 1.6,
          opacity: 0,
          transform: 'translate(-50%, -50%) scale(0.6)',
        }}
      />
      <svg
        width={size}
        height={size}
        viewBox={`0 0 ${VIEWBOX} ${VIEWBOX}`}
        className="block drop-shadow-[0_1px_2px_rgba(0,0,0,0.65)]"
      >
        <title>Remote pointer</title>
        <path
          d="M4 2 L4 19 L8.6 15.1 L11.6 22 L14.2 20.9 L11.2 14.1 L17 14 Z"
          fill="#ffffff"
          stroke="#0f172a"
          strokeWidth="1.5"
          strokeLinejoin="round"
        />
      </svg>
    </div>
  );
}
