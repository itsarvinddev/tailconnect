import { Maximize2, Minimize2, X } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { t } from '../../../lib/i18n';
import type { MeetStageParticipant } from '../../../lib/meetLayout';

function clamp(value: number) {
  return Math.max(0, Math.min(1, value));
}

// Fractions of free space, not absolute pixels. Preserve the chosen corner
// when the stage resizes, enters fullscreen or crosses to another display.
export function cameraPosition(left: number, top: number, width: number, height: number) {
  return { x: width > 0 ? clamp(left / width) : 0, y: height > 0 ? clamp(top / height) : 0 };
}

export function PresenterCamera({
  presenter,
  onHide,
}: {
  presenter: MeetStageParticipant;
  onHide: () => void;
}) {
  const areaRef = useRef<HTMLDivElement>(null);
  const video = useRef<HTMLVideoElement>(null);
  const drag = useRef<{ id: number; x: number; y: number } | null>(null);
  const [position, setPosition] = useState({ x: 1, y: 0.22 });
  const [large, setLarge] = useState(false);

  useEffect(() => {
    const el = video.current;
    if (!el || !presenter.stream) return;
    el.srcObject = presenter.stream;
    void el.play().catch(() => {});
    return () => {
      el.srcObject = null;
    };
  }, [presenter.stream]);

  const left = `${position.x * 100}%`;
  const top = `${position.y * 100}%`;
  const resizeLabel = t(large ? 'call.cameraSmaller' : 'call.cameraLarger');
  return (
    <div ref={areaRef} className="camera-area pointer-events-none absolute inset-3 z-20">
      <div
        data-touch-ui
        data-large={large || undefined}
        className="presenter-camera group pointer-events-auto absolute overflow-hidden rounded-2xl border border-line-strong bg-stage shadow-dock"
        style={{ left, top, transform: `translate(-${left}, -${top})` }}
      >
        <button
          type="button"
          className="block size-full touch-none cursor-grab active:cursor-grabbing focus-visible:outline-offset-[-3px]"
          aria-label={t('call.moveCamera', { name: presenter.label })}
          onPointerDown={(event) => {
            if (!event.isPrimary || event.button !== 0) return;
            const rect = event.currentTarget.parentElement?.getBoundingClientRect();
            if (!rect) return;
            event.currentTarget.setPointerCapture(event.pointerId);
            drag.current = {
              id: event.pointerId,
              x: event.clientX - rect.left,
              y: event.clientY - rect.top,
            };
          }}
          onPointerMove={(event) => {
            const current = drag.current;
            if (!current || current.id !== event.pointerId) return;
            const element = event.currentTarget;
            const area = areaRef.current?.getBoundingClientRect();
            if (!area) return;
            setPosition(
              cameraPosition(
                event.clientX - current.x - area.left,
                event.clientY - current.y - area.top,
                area.width - (element.parentElement?.offsetWidth ?? 0),
                area.height - (element.parentElement?.offsetHeight ?? 0),
              ),
            );
          }}
          onLostPointerCapture={() => {
            drag.current = null;
          }}
          onKeyDown={(event) => {
            const dx = Number(event.key === 'ArrowRight') - Number(event.key === 'ArrowLeft');
            const dy = Number(event.key === 'ArrowDown') - Number(event.key === 'ArrowUp');
            if (!dx && !dy) return;
            event.preventDefault();
            setPosition(({ x, y }) => ({ x: clamp(x + dx * 0.1), y: clamp(y + dy * 0.1) }));
          }}
        >
          <video
            ref={video}
            muted
            playsInline
            autoPlay
            className={`pointer-events-none size-full object-contain ${presenter.isSelf ? '-scale-x-100' : ''}`}
          />
        </button>
        <div className="absolute top-1 right-1 flex gap-1 rounded-full bg-black/65 p-0.5 text-white opacity-0 transition-opacity group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100">
          <button
            type="button"
            className="grid size-8 place-items-center rounded-full hover:bg-white/20"
            title={resizeLabel}
            aria-label={resizeLabel}
            onClick={() => setLarge((v) => !v)}
          >
            {large ? <Minimize2 size={16} /> : <Maximize2 size={16} />}
          </button>
          <button
            type="button"
            className="grid size-8 place-items-center rounded-full hover:bg-white/20"
            title={t('call.hideCamera')}
            aria-label={t('call.hideCamera')}
            onClick={onHide}
          >
            <X size={17} />
          </button>
        </div>
      </div>
    </div>
  );
}
