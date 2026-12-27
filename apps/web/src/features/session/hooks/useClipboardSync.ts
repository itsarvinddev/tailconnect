import type { ClipboardEvent } from '@tailconnect/protocol';
import { type RefObject, useCallback, useEffect, useRef } from 'react';
import { ApiError, api } from '../../../lib/api';
import {
  type ClipboardMIME,
  type ClipboardPayload,
  clipboardMIME,
  clipboardSHA256,
  createClipboardEvent,
  decodeClipboardBase64,
  decodeClipboardEvent,
  encodeClipboardBase64,
  readBrowserClipboard,
  writeBrowserClipboard,
} from '../../../lib/clipboard';
import type { TailConnectWebRTC } from '../../../lib/webrtc';

export const CLIPBOARD_ECHO_WINDOW_MS = 2500;
export const CLIPBOARD_4XX_BACKOFF_MS = 30_000;
export const CLIPBOARD_DEFAULT_BACKOFF_MS = 10_000;
export const CLIPBOARD_POLL_INTERVAL_MS = 1200;

export interface RecentBrowserWrite {
  mimeType: ClipboardMIME;
  until: number;
}

export function buildClipboardIdentity(mimeType: ClipboardMIME, sha256: string): string {
  return `${mimeType}:${sha256}`;
}

export function shouldAcceptIncomingClipboard(
  autoClipboardActive: boolean,
  ev: Pick<ClipboardEvent, 'origin_peer_id' | 'sensitive'>,
  myActorId: string,
): boolean {
  return autoClipboardActive && ev.origin_peer_id !== myActorId && !ev.sensitive;
}

export function computeClipboardErrorBackoffMs(err: unknown): number {
  return err instanceof ApiError && err.status >= 400 && err.status < 500
    ? CLIPBOARD_4XX_BACKOFF_MS
    : CLIPBOARD_DEFAULT_BACKOFF_MS;
}

export function evaluateRecentBrowserWriteEcho(
  recentWrite: RecentBrowserWrite | null,
  mimeType: ClipboardMIME,
  now: number,
): { suppressed: boolean; expired: boolean } {
  if (!recentWrite) return { suppressed: false, expired: false };
  if (now < recentWrite.until && recentWrite.mimeType === mimeType) {
    return { suppressed: true, expired: false };
  }
  if (now >= recentWrite.until) {
    return { suppressed: false, expired: true };
  }
  return { suppressed: false, expired: false };
}

export function isClipboardIdentityBackedOff(
  identity: string,
  failedIdentity: string,
  failedUntil: number,
  now: number,
): boolean {
  return identity === failedIdentity && now < failedUntil;
}

export function shouldTrackBrowserWriteEcho(mimeType: ClipboardMIME): boolean {
  return mimeType !== 'text/plain';
}

export function isPasteShortcutKeyEvent(
  ev: Pick<KeyboardEvent, 'ctrlKey' | 'metaKey' | 'key'>,
): boolean {
  return (ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'v';
}

export interface UseClipboardSyncOptions {
  isHost: boolean;
  autoClipboardActive: boolean;
  hasLocalDaemon: boolean;
  myActorId: string;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  rtcRef: RefObject<TailConnectWebRTC | null>;
}

export function useClipboardSync({
  isHost,
  autoClipboardActive,
  hasLocalDaemon,
  myActorId,
  viewerRoomId,
  viewerParticipantId,
  viewerToken,
  rtcRef,
}: UseClipboardSyncOptions) {
  const lastClipboardHashRef = useRef<string>('');
  const incomingClipboardQueueRef = useRef<Promise<void>>(Promise.resolve());
  const autoClipboardActiveRef = useRef<boolean>(autoClipboardActive);
  autoClipboardActiveRef.current = autoClipboardActive;
  const hasLocalDaemonRef = useRef<boolean>(hasLocalDaemon);
  hasLocalDaemonRef.current = hasLocalDaemon;
  // Background wl-paste/wl-copy spawns transient GNOME dock windows, so fall back to the focused Web Clipboard API when poll_safe is false.
  const localClipboardPollSafeRef = useRef<boolean | null>(null);
  // Browser writes re-encode PNG/HTML and change their SHA-256, so suppress same-MIME echoes briefly.
  const recentBrowserWriteRef = useRef<RecentBrowserWrite | null>(null);

  const handleIncomingAutoClipboard = useCallback(
    (ev: ClipboardEvent) => {
      const apply = async () => {
        if (!shouldAcceptIncomingClipboard(autoClipboardActiveRef.current, ev, myActorId)) {
          return;
        }
        const payload = await decodeClipboardEvent(ev);
        const identity = buildClipboardIdentity(payload.mimeType, ev.sha256);
        if (identity === lastClipboardHashRef.current) return;
        let written = false;
        if (hasLocalDaemonRef.current && localClipboardPollSafeRef.current !== false) {
          try {
            const res = await api.writeLocalClipboardPayload(
              encodeClipboardBase64(payload.data),
              payload.mimeType,
            );
            if (res.poll_safe === false) localClipboardPollSafeRef.current = false;
            written = res.written;
          } catch {}
        }
        if (!written && document.hasFocus()) {
          try {
            await writeBrowserClipboard(payload);
            written = true;
            if (shouldTrackBrowserWriteEcho(payload.mimeType)) {
              recentBrowserWriteRef.current = {
                mimeType: payload.mimeType,
                until: Date.now() + CLIPBOARD_ECHO_WINDOW_MS,
              };
            }
          } catch {}
        }
        if (written) lastClipboardHashRef.current = identity;
      };
      incomingClipboardQueueRef.current = incomingClipboardQueueRef.current
        .then(apply)
        .catch(() => {});
      return incomingClipboardQueueRef.current;
    },
    [myActorId],
  );

  useEffect(() => {
    if (isHost || !autoClipboardActive || !viewerRoomId || !viewerParticipantId || !viewerToken) {
      return;
    }
    let cancelled = false;
    let pollTimer: number | null = null;

    let syncing = false;
    let lastFailedIdentity = '';
    let lastFailedUntil = 0;

    const runClipboardSync = async (fn: () => Promise<void>) => {
      if (syncing || cancelled) return;
      syncing = true;
      try {
        await fn();
      } finally {
        syncing = false;
      }
    };

    const pushIfChanged = async (payload: ClipboardPayload) => {
      if (cancelled || !payload.data.byteLength) return;
      const hash = await clipboardSHA256(payload.data);
      const identity = buildClipboardIdentity(payload.mimeType, hash);
      if (identity === lastClipboardHashRef.current || cancelled) return;
      const now = Date.now();
      const echoCheck = evaluateRecentBrowserWriteEcho(
        recentBrowserWriteRef.current,
        payload.mimeType,
        now,
      );
      if (echoCheck.suppressed) {
        lastClipboardHashRef.current = identity;
        return;
      }
      if (echoCheck.expired) {
        recentBrowserWriteRef.current = null;
      }
      if (isClipboardIdentityBackedOff(identity, lastFailedIdentity, lastFailedUntil, now)) {
        return;
      }
      try {
        const sent = await rtcRef.current?.sendClipboard(payload);
        if (!sent && !cancelled) {
          const event = await createClipboardEvent(payload, viewerParticipantId);
          await api.syncRoomClipboard(
            viewerRoomId,
            {
              room_id: viewerRoomId,
              origin_peer_id: viewerParticipantId,
              mime_type: event.mime_type,
              content_base64: event.content_base64,
              sensitive: false,
            },
            { participantId: viewerParticipantId, token: viewerToken },
          );
        }
        if (!cancelled) {
          lastClipboardHashRef.current = identity;
          if (lastFailedIdentity === identity) {
            lastFailedIdentity = '';
            lastFailedUntil = 0;
          }
        }
      } catch (err) {
        const backoffMs = computeClipboardErrorBackoffMs(err);
        lastFailedIdentity = identity;
        lastFailedUntil = Date.now() + backoffMs;
      }
    };

    const syncFromBrowserClipboard = async () => {
      if (cancelled || !document.hasFocus() || !navigator.clipboard) return;
      try {
        const payload = await readBrowserClipboard();
        if (payload) await pushIfChanged(payload);
      } catch {}
    };

    const pollDaemonClipboardOnce = async () => {
      if (cancelled) return;
      if (hasLocalDaemon && localClipboardPollSafeRef.current !== false) {
        let res: Awaited<ReturnType<typeof api.readLocalClipboard>>;
        try {
          res = await api.readLocalClipboard();
        } catch {
          await syncFromBrowserClipboard();
          return;
        }
        if (cancelled) return;
        if (res.poll_safe === false) {
          localClipboardPollSafeRef.current = false;
          if (pollTimer !== null) {
            window.clearInterval(pollTimer);
            pollTimer = null;
          }
          await syncFromBrowserClipboard();
          return;
        }
        localClipboardPollSafeRef.current = true;
        if (res.available && !res.sensitive) {
          let payload: ClipboardPayload;
          try {
            const mimeType = clipboardMIME(res.mime_type || 'text/plain');
            const data =
              res.content_base64 !== undefined
                ? decodeClipboardBase64(res.content_base64)
                : new TextEncoder().encode(res.text || '');
            payload = { mimeType, data };
          } catch {
            return;
          }
          await pushIfChanged(payload);
        }
        return;
      }
      await syncFromBrowserClipboard();
    };

    const pollDaemonClipboard = () => runClipboardSync(pollDaemonClipboardOnce);

    const onWindowFocus = () => {
      void runClipboardSync(syncFromBrowserClipboard);
    };
    const onKeyDownSync = (ev: KeyboardEvent) => {
      if (isPasteShortcutKeyEvent(ev)) {
        void runClipboardSync(syncFromBrowserClipboard);
      }
    };

    void pollDaemonClipboard().then(() => {
      if (!cancelled && hasLocalDaemon && localClipboardPollSafeRef.current === true) {
        pollTimer = window.setInterval(
          () => void pollDaemonClipboard(),
          CLIPBOARD_POLL_INTERVAL_MS,
        );
      }
    });
    window.addEventListener('focus', onWindowFocus);
    window.addEventListener('keydown', onKeyDownSync, true);
    return () => {
      cancelled = true;
      if (pollTimer !== null) window.clearInterval(pollTimer);
      window.removeEventListener('focus', onWindowFocus);
      window.removeEventListener('keydown', onKeyDownSync, true);
    };
  }, [
    isHost,
    autoClipboardActive,
    hasLocalDaemon,
    viewerRoomId,
    viewerParticipantId,
    viewerToken,
    rtcRef,
  ]);

  return {
    handleIncomingAutoClipboard,
  };
}
