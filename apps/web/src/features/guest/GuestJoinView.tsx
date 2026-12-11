import type { ApprovalState, RoomInfoResponse } from '@tailassist/protocol';
import { Clock, Lock, ShieldAlert, UserCheck } from 'lucide-react';
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { TailAssistLogo } from '../../components/BrandLogo';
import { LanguageSwitcher } from '../../components/LanguageSwitcher';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import { ApiError, api } from '../../lib/api';
import {
  clearParticipantSession,
  clearRoomParticipantSessions,
} from '../../lib/participantSession';
import { SignalingSocket } from '../../lib/ws';

const SessionWorkspace = lazy(() =>
  import('../session/SessionWorkspace').then((m) => ({ default: m.SessionWorkspace })),
);

interface GuestJoinViewProps {
  roomId: string;
  token: string;
  initialPin?: string;
  initialParticipantId?: string;
  initialApprovalState?: ApprovalState;
  initialDisplayName?: string;
  knownIdentity?: boolean;
  directRemote?: boolean;
  remoteHostLabel?: string;
  remoteHostOS?: string;
  onExitGuestMode: () => void;
}

const PIN_SLOTS = [0, 1, 2, 3, 4, 5] as const;

export function GuestJoinView({
  roomId,
  token,
  initialPin,
  initialParticipantId,
  initialApprovalState,
  initialDisplayName,
  knownIdentity = false,
  directRemote = false,
  remoteHostLabel,
  remoteHostOS,
  onExitGuestMode,
}: GuestJoinViewProps) {
  const [displayName, setDisplayName] = useState(initialDisplayName ?? '');
  const [pinDigits, setPinDigits] = useState<string[]>(() => {
    const cleaned = (initialPin ?? '').replace(/\D/g, '').slice(0, 6);
    return Array.from({ length: 6 }, (_, i) => cleaned[i] ?? '');
  });
  const [participantId, setParticipantId] = useState<string | null>(initialParticipantId ?? null);
  const [approvalState, setApprovalState] = useState<ApprovalState | null>(
    initialApprovalState ?? null,
  );
  const [roomInfo, setRoomInfo] = useState<RoomInfoResponse | null>(null);
  const [loadingInfo, setLoadingInfo] = useState(!initialParticipantId);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const otpRefs = useRef<Array<HTMLInputElement | null>>([]);
  const autoSubmittedRef = useRef(false);

  const pin = pinDigits.join('');

  // Query room metadata (require_pin, host_name) + Tailscale WhoIs identity so
  // known Tailscale users skip the name prompt and code-free meetings skip PIN entry.
  useEffect(() => {
    if (initialParticipantId) {
      setLoadingInfo(false);
      return;
    }
    let cancelled = false;
    setLoadingInfo(true);
    void api
      .getRoomInfo(roomId, token)
      .then((info) => {
        if (cancelled) return;
        setRoomInfo(info);
        if (info.caller_known && info.caller_display_name) {
          setDisplayName((prev) => prev.trim() || info.caller_display_name || '');
        }
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        // Surface host-unreachable proxy errors (e.g. missing cross-account Funnel)
        // immediately instead of letting the user type a 6-digit PIN into a dead host.
        if (
          err instanceof ApiError &&
          (err.code === 'remote_unreachable' || err.status === 502 || err.status === 504)
        ) {
          setError(err.message);
        }
        // Fallback cleanly to standard form if an older host doesn't expose /info (404/405).
      })
      .finally(() => {
        if (!cancelled) setLoadingInfo(false);
      });
    return () => {
      cancelled = true;
    };
  }, [roomId, token, initialParticipantId]);

  const requirePin = roomInfo ? roomInfo.require_pin : true;
  const resolvedName =
    displayName.trim() || roomInfo?.caller_display_name?.trim() || initialDisplayName?.trim() || '';
  const hasKnownName = Boolean(
    (knownIdentity && resolvedName) || (roomInfo?.caller_known && roomInfo?.caller_display_name),
  );

  const submitJoin = useCallback(
    async (nameToUse: string, pinToUse: string, isPinRequired: boolean) => {
      if (isPinRequired && pinToUse.length !== 6) return;
      setSubmitting(true);
      setError(null);
      try {
        const resp = await api.requestJoin(roomId, {
          token,
          pin: isPinRequired ? pinToUse : '',
          display_name: nameToUse.trim() || 'Guest',
          role: roomInfo?.caller_known || knownIdentity ? 'peer' : 'guest',
        });
        setParticipantId(resp.participant.id);
        setApprovalState(resp.participant.approval_state);
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Unable to join meeting');
      } finally {
        setSubmitting(false);
      }
    },
    [roomId, token, roomInfo?.caller_known, knownIdentity],
  );

  // Auto-join immediately with zero extra clicks when user identity is already
  // known AND either no code is required OR a 6-digit code was already supplied.
  useEffect(() => {
    if (loadingInfo || participantId || autoSubmittedRef.current) return;
    if (!hasKnownName || !resolvedName) return;
    if (!requirePin || pin.length === 6) {
      autoSubmittedRef.current = true;
      void submitJoin(resolvedName, pin, requirePin);
    }
  }, [loadingInfo, participantId, hasKnownName, resolvedName, requirePin, pin, submitJoin]);

  // Listen live on WebSocket while waiting for host approval.
  useEffect(() => {
    if (!participantId || approvalState !== 'pending_approval') return;
    const sock = new SignalingSocket({
      roomId,
      participantId,
      token,
      onMessage: (env) => {
        if (env.type === 'approval_update') {
          const payload = env.payload as
            | { participant?: { approval_state?: ApprovalState } }
            | undefined;
          if (payload?.participant?.approval_state) {
            if (payload.participant.approval_state === 'revoked') {
              clearParticipantSession(roomId, participantId);
            }
            setApprovalState(payload.participant.approval_state);
          }
        }
      },
    });
    sock.connect();
    return () => sock.close();
  }, [roomId, token, participantId, approvalState]);

  const handleDigitChange = (idx: number, raw: string) => {
    const cleaned = raw.replace(/\D/g, '');
    if (!cleaned) {
      setPinDigits((prev) => {
        const next = [...prev];
        next[idx] = '';
        return next;
      });
      return;
    }
    if (cleaned.length > 1) {
      setPinDigits((prev) => {
        const next = [...prev];
        for (let i = 0; i < cleaned.length && idx + i < 6; i++) {
          next[idx + i] = cleaned[i];
        }
        return next;
      });
      const focusIdx = Math.min(5, idx + cleaned.length);
      otpRefs.current[focusIdx]?.focus();
      return;
    }
    setPinDigits((prev) => {
      const next = [...prev];
      next[idx] = cleaned;
      return next;
    });
    if (idx < 5) {
      otpRefs.current[idx + 1]?.focus();
    }
  };

  const handleDigitKeyDown = (idx: number, e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Backspace' && !pinDigits[idx] && idx > 0) {
      otpRefs.current[idx - 1]?.focus();
    } else if (e.key === 'ArrowLeft' && idx > 0) {
      e.preventDefault();
      otpRefs.current[idx - 1]?.focus();
    } else if (e.key === 'ArrowRight' && idx < 5) {
      e.preventDefault();
      otpRefs.current[idx + 1]?.focus();
    }
  };

  const handleDigitPaste = (e: React.ClipboardEvent<HTMLInputElement>) => {
    const pasted = e.clipboardData.getData('text').replace(/\D/g, '').slice(0, 6);
    if (!pasted) return;
    e.preventDefault();
    const next = ['', '', '', '', '', ''];
    for (let i = 0; i < pasted.length; i++) {
      next[i] = pasted[i];
    }
    setPinDigits(next);
    otpRefs.current[Math.min(5, pasted.length)]?.focus();
  };

  const handleJoin = async (e: React.FormEvent) => {
    e.preventDefault();
    await submitJoin(resolvedName, pin, requirePin);
  };

  const viewerSession = useMemo(() => {
    if (!participantId || approvalState !== 'approved') return null;
    return {
      roomId,
      participantId,
      token,
      displayName: resolvedName || 'Guest',
      directRemote: directRemote || Boolean(roomInfo?.direct_remote),
      remoteHostLabel: remoteHostLabel || roomInfo?.host_name,
      remoteHostOS,
    };
  }, [
    roomId,
    participantId,
    token,
    approvalState,
    resolvedName,
    directRemote,
    roomInfo?.direct_remote,
    roomInfo?.host_name,
    remoteHostLabel,
    remoteHostOS,
  ]);

  const handleExitGuestMode = useCallback(() => {
    clearRoomParticipantSessions(roomId);
    onExitGuestMode();
  }, [roomId, onExitGuestMode]);

  if (viewerSession) {
    return (
      <div className="flex h-dvh w-screen flex-col overflow-hidden bg-canvas text-ink">
        <Suspense
          fallback={
            <div className="flex flex-1 items-center justify-center bg-canvas p-8 text-xs text-ink-3">
              Connecting session workspace…
            </div>
          }
        >
          <SessionWorkspace viewerSession={viewerSession} onLeaveViewer={handleExitGuestMode} />
        </Suspense>
      </div>
    );
  }

  return (
    <div className="flex h-dvh w-screen flex-col overflow-y-auto bg-canvas text-ink">
      {/* Quiet Corner Controls */}
      <div className="flex shrink-0 items-center justify-between gap-2 px-5 py-4">
        <div className="flex items-center gap-2">
          {remoteHostLabel && (
            <>
              <button
                type="button"
                onClick={handleExitGuestMode}
                className="inline-flex h-7 items-center rounded-md border border-line-strong bg-surface px-2.5 text-xs font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                ← Back to Devices
              </button>
              <span className="rounded border border-line bg-surface px-2 py-0.5 font-mono text-[10.5px] text-ink-2">
                App ↔ {remoteHostLabel}
              </span>
            </>
          )}
        </div>
        <div className="flex items-center gap-2">
          <LanguageSwitcher />
          <ThemeSwitcher compact />
        </div>
      </div>

      {/* Open-Surface Centered Entry */}
      <main className="mx-auto flex w-full max-w-[360px] flex-1 flex-col items-center justify-center px-6 pb-16 text-center">
        <TailAssistLogo size={44} className="shrink-0" />

        <h1 className="mt-4 text-[20px] font-semibold tracking-tight text-ink">
          {roomInfo?.title || 'Join Meeting'}
        </h1>
        <p className="mt-1 text-[13px] text-ink-2">
          {requirePin
            ? hasKnownName
              ? `Enter the 6-digit code shared by ${roomInfo?.host_name || 'the host'}.`
              : `Enter your name and the 6-digit code shared by ${roomInfo?.host_name || 'the host'}.`
            : hasKnownName
              ? `Connecting to ${roomInfo?.host_name || 'the host'}…`
              : `Enter your name to join ${roomInfo?.host_name || 'the host'}’s meeting.`}
        </p>

        {approvalState === 'pending_approval' ? (
          <div className="mt-7 w-full space-y-2.5 rounded-lg border border-line bg-rail p-6 text-center">
            <div className="mx-auto flex h-9 w-9 items-center justify-center rounded-full bg-warn-soft text-warn-text">
              <Clock className="h-4.5 w-4.5 animate-pulse" />
            </div>
            <p className="text-sm font-semibold text-ink">Waiting for host approval</p>
            <p className="text-xs leading-relaxed text-ink-2">
              You will join the meeting automatically as soon as the host admits your request.
            </p>
          </div>
        ) : approvalState === 'revoked' ? (
          <div className="mt-7 w-full space-y-2.5 rounded-lg border border-line bg-danger-soft p-6 text-center">
            <ShieldAlert className="mx-auto h-6 w-6 text-danger-text" />
            <p className="text-sm font-semibold text-ink">Session declined or ended</p>
            <p className="text-xs text-ink-2">Ask the host for a fresh invite link.</p>
          </div>
        ) : loadingInfo ? (
          <div className="mt-7 w-full rounded-lg border border-line bg-rail p-6 text-center text-xs text-ink-2">
            Checking meeting settings…
          </div>
        ) : (
          <form onSubmit={(e) => void handleJoin(e)} className="mt-7 w-full space-y-4 text-left">
            {hasKnownName ? (
              <div className="flex items-center gap-2 rounded-lg border border-line bg-rail px-3 py-2 text-xs">
                <UserCheck className="h-3.5 w-3.5 shrink-0 text-live-text" />
                <span className="text-ink-2">Joining as</span>
                <span className="truncate font-semibold text-ink">{resolvedName}</span>
              </div>
            ) : (
              <div>
                <label htmlFor="guest-name" className="block text-xs font-medium text-ink-2">
                  Your name
                </label>
                <input
                  id="guest-name"
                  type="text"
                  required
                  autoComplete="name"
                  value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)}
                  placeholder="e.g. Maya"
                  className="mt-1.5 h-9 w-full rounded-md border border-line-strong bg-inset px-3 text-[13px] text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
                />
              </div>
            )}

            {requirePin && (
              <div>
                <span className="block text-xs font-medium text-ink-2">Join Code (6 digits)</span>
                <div className="mt-1.5 grid grid-cols-[repeat(3,minmax(0,1fr))_12px_repeat(3,minmax(0,1fr))] items-center gap-1.5">
                  {PIN_SLOTS.slice(0, 3).map((slot) => (
                    <input
                      key={slot}
                      ref={(el) => {
                        otpRefs.current[slot] = el;
                      }}
                      type="text"
                      inputMode="numeric"
                      autoComplete="one-time-code"
                      maxLength={6}
                      value={pinDigits[slot]}
                      onChange={(e) => handleDigitChange(slot, e.target.value)}
                      onKeyDown={(e) => handleDigitKeyDown(slot, e)}
                      onPaste={handleDigitPaste}
                      aria-label={`Code digit ${slot + 1}`}
                      className="h-11 w-full rounded-md border border-line-strong bg-inset text-center font-mono text-lg font-semibold text-ink focus:border-accent focus:outline-none"
                    />
                  ))}
                  <span aria-hidden="true" className="text-center font-mono text-xs text-ink-3">
                    –
                  </span>
                  {PIN_SLOTS.slice(3, 6).map((slot) => (
                    <input
                      key={slot}
                      ref={(el) => {
                        otpRefs.current[slot] = el;
                      }}
                      type="text"
                      inputMode="numeric"
                      maxLength={6}
                      value={pinDigits[slot]}
                      onChange={(e) => handleDigitChange(slot, e.target.value)}
                      onKeyDown={(e) => handleDigitKeyDown(slot, e)}
                      onPaste={handleDigitPaste}
                      aria-label={`Code digit ${slot + 1}`}
                      className="h-11 w-full rounded-md border border-line-strong bg-inset text-center font-mono text-lg font-semibold text-ink focus:border-accent focus:outline-none"
                    />
                  ))}
                </div>
              </div>
            )}

            {error && (
              <div className="rounded-md bg-danger-soft px-3 py-2 text-xs text-danger-text">
                {error}
              </div>
            )}

            <button
              type="submit"
              disabled={
                submitting ||
                (requirePin && pin.length !== 6) ||
                (!hasKnownName && !displayName.trim())
              }
              className="ta-primary-shadow inline-flex h-9 w-full items-center justify-center rounded-md bg-accent px-4 text-[13px] font-medium text-accent-ink transition hover:bg-accent-hover disabled:cursor-not-allowed disabled:opacity-45"
            >
              {submitting ? 'Joining…' : 'Join Meeting'}
            </button>
          </form>
        )}

        <p className="mt-6 inline-flex items-center gap-1.5 text-[11.5px] text-ink-3">
          <Lock className="h-3 w-3 shrink-0" aria-hidden="true" />
          Direct WebRTC · Share screen &amp; remote control either way
        </p>
      </main>
    </div>
  );
}
