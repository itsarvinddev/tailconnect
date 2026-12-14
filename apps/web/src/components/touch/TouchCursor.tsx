import { type ReactNode, useEffect, useRef } from 'react';
import { t } from '../../lib/i18n';
import {
  TOUCH_CURSOR_VIEWBOX,
  type TouchCursorDrawing,
  touchCursorShape,
} from './touchCursorShapes';

export interface TouchCursorProps {
  /** Cursor position in pixels, relative to the stage's top-left corner. */
  left: number;
  top: number;
  /** Rendered edge length in pixels; grows with the zoom level. */
  size: number;
  /** True while a button is held — renders the press ring. */
  pressed: boolean;
  visible: boolean;
  /** Host cursor shape name; unknown or missing names draw the arrow. */
  shape?: string | null;
}

const VIEWBOX = TOUCH_CURSOR_VIEWBOX;
const INK = 'var(--accent-ink)';
const PAPER = 'var(--accent)';

/** Filled outline: accent body, contrasting edge. */
function Solid({ d, transform }: { d: string; transform?: string }) {
  return (
    <path
      d={d}
      transform={transform}
      fill={PAPER}
      stroke={INK}
      strokeWidth="1.5"
      strokeLinejoin="round"
    />
  );
}

/** Stroked line with a contrasting outline so it reads on any background. */
function Line({ d }: { d: string }) {
  return (
    <>
      <path d={d} fill="none" stroke={PAPER} strokeWidth="4.5" strokeLinecap="round" />
      <path d={d} fill="none" stroke={INK} strokeWidth="2" strokeLinecap="round" />
    </>
  );
}

const DOUBLE_ARROW = 'M2 12 L7 7 V10 H17 V7 L22 12 L17 17 V14 H7 V17 Z';

function drawing(id: TouchCursorDrawing): ReactNode {
  switch (id) {
    case 'ibeam':
      return (
        <Line d="M8.5 3 Q12 3 12 6 V18 Q12 21 8.5 21 M15.5 3 Q12 3 12 6 M15.5 21 Q12 21 12 18" />
      );
    case 'hand':
      return (
        <Solid d="M10 3 A1.6 1.6 0 0 1 13.2 3 V10.4 A1.5 1.5 0 0 1 16.1 10.6 V11.2 A1.5 1.5 0 0 1 19 11.6 V12.4 A1.4 1.4 0 0 1 21.6 13 V16.4 C21.6 19.8 19.4 22.4 16 22.4 H13.6 C11.6 22.4 10.2 21.6 9 20 L4.9 14.6 A1.6 1.6 0 0 1 7.4 12.6 L10 15 Z" />
      );
    case 'resize-ew':
      return <Solid d={DOUBLE_ARROW} />;
    case 'resize-ns':
      return <Solid d={DOUBLE_ARROW} transform="rotate(90 12 12)" />;
    case 'resize-nesw':
      return <Solid d={DOUBLE_ARROW} transform="rotate(-45 12 12)" />;
    case 'resize-nwse':
      return <Solid d={DOUBLE_ARROW} transform="rotate(45 12 12)" />;
    case 'crosshair':
      return <Line d="M12 2.5 V21.5 M2.5 12 H21.5" />;
    case 'grab':
      return (
        <Solid d="M7 12 V6 A1.4 1.4 0 0 1 9.8 6 V10.5 V4.4 A1.4 1.4 0 0 1 12.6 4.4 V10.5 V5.4 A1.4 1.4 0 0 1 15.4 5.4 V11 V7.6 A1.4 1.4 0 0 1 18.2 7.6 V15 C18.2 19 15.8 21.5 12.4 21.5 C9.6 21.5 8 20.2 6.6 18.2 L3.8 14 A1.5 1.5 0 0 1 6.2 12.2 Z" />
      );
    case 'grabbing':
      return (
        <Solid d="M7 11.5 V9.4 A1.4 1.4 0 0 1 9.8 9.4 V8.6 A1.4 1.4 0 0 1 12.6 8.6 V9 A1.4 1.4 0 0 1 15.4 9 V9.8 A1.4 1.4 0 0 1 18.2 9.8 V15 C18.2 19 15.8 21.5 12.4 21.5 C9.6 21.5 8 20.2 6.6 18.2 L4.6 15 A1.5 1.5 0 0 1 7 13.2 Z" />
      );
    case 'not-allowed':
      return <Line d="M12 4 A8 8 0 1 0 12.001 4 Z M6.4 6.4 L17.6 17.6" />;
    case 'wait':
      return <Solid d="M7 3 H17 V6.5 L13.2 12 L17 17.5 V21 H7 V17.5 L10.8 12 L7 6.5 Z" />;
    case 'move':
      return (
        <Solid d="M12 2 L15.5 5.5 H13 V11 H18.5 V8.5 L22 12 L18.5 15.5 V13 H13 V18.5 H15.5 L12 22 L8.5 18.5 H11 V13 H5.5 V15.5 L2 12 L5.5 8.5 V11 H11 V5.5 H8.5 Z" />
      );
    default:
      return <Solid d="M4 2 L4 19 L8.6 15.1 L11.6 22 L14.2 20.9 L11.2 14.1 L17 14 Z" />;
  }
}

/**
 * Local cursor drawn over the remote picture for touch input.
 *
 * It is a transform-only element (`translate3d` + `will-change`) so moving it
 * never invalidates layout, and it is `pointer-events-none` so it can never
 * swallow a gesture.
 */
export function TouchCursor({ left, top, size, pressed, visible, shape }: TouchCursorProps) {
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

  const { drawing: drawingId, hotX, hotY } = touchCursorShape(shape);
  const scale = size / VIEWBOX;
  const offsetX = -hotX * scale;
  const offsetY = -hotY * scale;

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
        className="absolute top-0 left-0 block rounded-full border-2 border-accent transition-[opacity,transform] duration-150 ease-out"
        style={{
          left: -offsetX,
          top: -offsetY,
          width: size * 1.6,
          height: size * 1.6,
          opacity: 0,
          transform: 'translate(-50%, -50%) scale(0.6)',
        }}
      />
      <svg width={size} height={size} viewBox={`0 0 ${VIEWBOX} ${VIEWBOX}`} className="block">
        <title>{t('touch.cursor.label')}</title>
        {drawing(drawingId)}
      </svg>
    </div>
  );
}
