import { useEffect, useState } from 'react';
import { api } from '../../../lib/api';
import { type MacControlLimit, macControlLimit } from '../../../lib/hostServices';
import { isEditableKeyboardTarget } from '../sessionHelpers';

const HOST_LOCK_POLL_MS = 3000;

interface HostInputState {
  backend?: string;
  ready?: boolean;
}

/**
 * Tracks whether the Mac this viewer controls is locked, from the host's health
 * (`input_backend`). Only the backend string and ready flag are kept; nothing
 * typed is ever stored here. A failed fetch reports no limit, which keeps the
 * viewer's behaviour exactly as it was before lock awareness existed.
 */
export function useViewerHostLock(enabled: boolean): MacControlLimit | undefined {
  const [hostInput, setHostInput] = useState<HostInputState | null>(null);

  useEffect(() => {
    if (!enabled) {
      setHostInput(null);
      return;
    }
    let cancelled = false;
    // Polls can overlap on a slow link. Only the newest answer counts, so a
    // late reply cannot put back a state the host has already left.
    let sent = 0;
    let applied = 0;
    const poll = () => {
      const id = ++sent;
      void api
        .getHealth()
        .then((h) => {
          if (cancelled || id < applied) return;
          applied = id;
          setHostInput((prev) =>
            prev && prev.backend === h.input_backend && prev.ready === h.input_ready
              ? prev
              : { backend: h.input_backend, ready: h.input_ready },
          );
        })
        .catch(() => {
          if (cancelled || id < applied) return;
          applied = id;
          setHostInput(null);
        });
    };
    poll();
    const timer = window.setInterval(poll, HOST_LOCK_POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [enabled]);

  const limit = enabled ? macControlLimit(hostInput?.backend, hostInput?.ready) : undefined;

  // When Remote unlock starts, move keyboard focus off any local text field (chat
  // composer, dialogs) so the password goes to the lock screen, never into
  // local text state. The touch keyboard's hidden field already forwards every
  // key to the host and clears itself, so it keeps focus.
  useEffect(() => {
    if (limit !== 'unlock') return;
    const active = document.activeElement;
    if (
      active instanceof HTMLElement &&
      isEditableKeyboardTarget(active) &&
      active.dataset.touchUi !== 'true'
    ) {
      active.blur();
    }
  }, [limit]);

  return limit;
}
