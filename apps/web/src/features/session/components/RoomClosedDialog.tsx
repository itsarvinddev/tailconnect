import type { RoomClosedState } from '../sessionHelpers';

export interface RoomClosedDialogProps {
  roomClosedState: RoomClosedState | null;
  onReturnNow: () => void;
}

/**
 * Animated 3-second countdown overlay displayed when the Host closes the meeting or session.
 */
export function RoomClosedDialog({ roomClosedState, onReturnNow }: RoomClosedDialogProps) {
  if (!roomClosedState) return null;

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Meeting ended"
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-4 backdrop-blur-sm"
    >
      <div className="ta-dock-shadow w-full max-w-sm space-y-5 rounded-2xl border border-line-strong bg-rail p-6 text-center">
        <div className="relative mx-auto flex h-16 w-16 items-center justify-center">
          <svg className="h-16 w-16 -rotate-90" viewBox="0 0 64 64" aria-hidden="true">
            <circle
              cx="32"
              cy="32"
              r="27"
              fill="none"
              stroke="currentColor"
              strokeWidth="4"
              className="text-surface-active"
            />
            <circle
              cx="32"
              cy="32"
              r="27"
              fill="none"
              stroke="currentColor"
              strokeWidth="4"
              strokeLinecap="round"
              strokeDasharray={169.65}
              strokeDashoffset={169.65 * (1 - Math.max(0, roomClosedState.secondsLeft) / 3)}
              className="text-accent transition-all duration-700 ease-linear"
            />
          </svg>
          <span className="absolute font-mono text-xl font-bold text-ink">
            {roomClosedState.secondsLeft}
          </span>
        </div>

        <div className="space-y-1.5">
          <h3 className="text-[15px] font-semibold text-ink">Session Ended</h3>
          <p className="text-xs leading-relaxed text-ink-2">{roomClosedState.reason}</p>
          <p className="font-mono text-[11px] text-ink-3">
            Closing automatically in {roomClosedState.secondsLeft}s…
          </p>
        </div>

        <button
          type="button"
          onClick={onReturnNow}
          className="ta-primary-shadow inline-flex h-9 w-full items-center justify-center rounded-lg bg-accent px-4 text-xs font-semibold text-accent-ink transition hover:bg-accent-hover"
        >
          Return Now
        </button>
      </div>
    </div>
  );
}
