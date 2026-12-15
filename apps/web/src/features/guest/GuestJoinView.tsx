import type { ApprovalState, RoomInfoResponse } from '@tailassist/protocol';
import {
  ArrowLeft,
  Clock,
  Loader2,
  Lock,
  Monitor,
  RefreshCw,
  ShieldAlert,
  UserCheck,
  Video,
} from 'lucide-react';
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { TailAssistLogo } from '../../components/BrandLogo';
import { LanguageSwitcher } from '../../components/LanguageSwitcher';
import { ThemeSwitcher } from '../../components/ThemeSwitcher';
import { Button } from '../../components/ui/Button';
import { ApiError, api } from '../../lib/api';
import { useI18n } from '../../lib/i18n';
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

type InviteFailure = 'unreachable' | 'invalid';

function inviteFailure(err: unknown): InviteFailure {
  return err instanceof ApiError &&
    (err.status === 401 || err.status === 404 || err.status === 410 || err.code === 'invalid_token')
    ? 'invalid'
    : 'unreachable';
}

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
  const { t } = useI18n();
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
  const [failure, setFailure] = useState<InviteFailure | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<'join.error' | 'join.locked' | null>(null);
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
    if (attempt > 0) autoSubmittedRef.current = false;
    setLoadingInfo(true);
    setRoomInfo(null);
    setFailure(null);
    setError(null);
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
        // Older hosts have no /info route. A typed 404 means the invitation itself is gone.
        if (err instanceof ApiError && !err.code && [404, 405].includes(err.status)) return;
        setFailure(inviteFailure(err));
      })
      .finally(() => {
        if (!cancelled) setLoadingInfo(false);
      });
    return () => {
      cancelled = true;
    };
  }, [roomId, token, initialParticipantId, attempt]);

  const requirePin = roomInfo ? roomInfo.require_pin : true;
  const resolvedName =
    displayName.trim() || roomInfo?.caller_display_name?.trim() || initialDisplayName?.trim() || '';
  const hasKnownName = Boolean(
    (knownIdentity && resolvedName) || (roomInfo?.caller_known && roomInfo?.caller_display_name),
  );
  const joinName = hasKnownName ? resolvedName : displayName.trim();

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
        if (err instanceof ApiError && (err.code === 'invalid_pin' || err.code === 'pin_locked')) {
          // A host can turn the code requirement on while the invitation is open.
          setRoomInfo((info) => info && { ...info, require_pin: true });
          setError(err.code === 'pin_locked' ? 'join.locked' : 'join.error');
        } else {
          setFailure(inviteFailure(err));
        }
      } finally {
        setSubmitting(false);
      }
    },
    [roomId, token, roomInfo?.caller_known, knownIdentity],
  );

  // Auto-join immediately with zero extra clicks when user identity is already
  // known AND either no code is required OR a 6-digit code was already supplied.
  useEffect(() => {
    if (loadingInfo || failure || participantId || autoSubmittedRef.current) return;
    if (!hasKnownName || !resolvedName) return;
    if (!requirePin || pin.length === 6) {
      autoSubmittedRef.current = true;
      void submitJoin(resolvedName, pin, requirePin);
    }
  }, [
    loadingInfo,
    failure,
    participantId,
    hasKnownName,
    resolvedName,
    requirePin,
    pin,
    submitJoin,
  ]);

  // Listen live on WebSocket while waiting for host approval.
  useEffect(() => {
    if (!participantId || approvalState !== 'pending_approval' || failure) return;
    let cancelled = false;
    const sock = new SignalingSocket({
      roomId,
      participantId,
      token,
      onStateChange: (state) => {
        if (cancelled || state !== 'closed') return;
        // Only a reconnect timeout can be retried. A host closing the room or
        // revoking this participant is terminal for the current invitation.
        if (sock.reconnectBudgetRemainingMs() === 0) setFailure('unreachable');
        else setApprovalState('revoked');
      },
      onMessage: (env) => {
        if (env.type === 'approval_update') {
          const payload = env.payload as
            | { room_closed?: boolean; participant?: { approval_state?: ApprovalState } }
            | undefined;
          if (payload?.room_closed) {
            clearRoomParticipantSessions(roomId);
            setApprovalState('revoked');
            return;
          }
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
    return () => {
      cancelled = true;
      sock.close();
    };
  }, [roomId, token, participantId, approvalState, failure]);

  const handleDigitChange = (idx: number, raw: string) => {
    setError(null);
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
    setError(null);
    const next = ['', '', '', '', '', ''];
    for (let i = 0; i < pasted.length; i++) {
      next[i] = pasted[i];
    }
    setPinDigits(next);
    otpRefs.current[Math.min(5, pasted.length)]?.focus();
  };

  const handleJoin = async (e: React.FormEvent) => {
    e.preventDefault();
    if (submitting || !joinName) return;
    await submitJoin(joinName, pin, requirePin);
  };

  const viewerSession = useMemo(() => {
    if (!participantId || approvalState !== 'approved') return null;
    return {
      roomId,
      participantId,
      token,
      displayName: resolvedName || 'Guest',
      title: roomInfo?.title,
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
    roomInfo?.title,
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
            <div
              role="status"
              className="flex flex-1 items-center justify-center gap-3 bg-canvas p-8 text-sm text-ink-2"
            >
              <Loader2 size={18} aria-hidden className="motion-safe:animate-spin" />
              {t('join.opening')}
            </div>
          }
        >
          <SessionWorkspace viewerSession={viewerSession} onLeaveViewer={handleExitGuestMode} />
        </Suspense>
      </div>
    );
  }

  const host = roomInfo?.host_name || remoteHostLabel;
  const remote = directRemote || roomInfo?.direct_remote;
  const type = t(remote ? 'session.remoteSession' : 'call.meeting');
  const title = roomInfo?.title || (remote ? type : t('join.title'));
  const Icon = remote ? Monitor : Video;
  const pending = approvalState === 'pending_approval' && !failure;
  const declined = approvalState === 'revoked';
  const ready = !pending && !declined && !failure && !loadingInfo;
  const statusIcon = pending ? (
    <Clock size={20} aria-hidden />
  ) : (
    <ShieldAlert size={20} aria-hidden />
  );
  const digitClass =
    'h-13 w-full min-w-0 rounded-xl border border-line-strong bg-inset text-center font-display text-2xl font-semibold text-ink tabular-nums aria-invalid:border-danger focus:bg-surface';
  const digit = (slot: number) => (
    <input
      key={slot}
      ref={(el) => {
        otpRefs.current[slot] = el;
      }}
      type="text"
      inputMode="numeric"
      autoComplete={slot === 0 ? 'one-time-code' : 'off'}
      maxLength={6}
      value={pinDigits[slot]}
      disabled={submitting}
      aria-invalid={Boolean(error)}
      aria-describedby={error ? 'join-error' : undefined}
      onFocus={(e) => e.currentTarget.select()}
      onChange={(e) => handleDigitChange(slot, e.target.value)}
      onKeyDown={(e) => handleDigitKeyDown(slot, e)}
      onPaste={handleDigitPaste}
      aria-label={t('join.digit', { n: slot + 1 })}
      className={digitClass}
    />
  );

  return (
    <div className="flex h-dvh w-screen flex-col overflow-y-auto bg-canvas text-ink">
      <header className="flex shrink-0 items-center justify-between gap-2 px-4 py-3 sm:px-8 sm:py-4 [html[data-shell=mac]_&]:pt-9">
        <div className="flex shrink-0 items-center gap-2.5">
          <TailAssistLogo size={32} />
          <span aria-hidden className="font-display text-lg font-semibold max-[500px]:hidden">
            TailAssist
          </span>
        </div>
        <div className="flex min-w-0 items-center gap-2">
          <LanguageSwitcher className="min-w-0 max-[370px]:[&_select]:w-11 max-[370px]:[&_select]:px-0 max-[370px]:[&_select]:text-transparent max-[370px]:[&_option]:text-ink max-[370px]:[&_svg:last-child]:hidden" />
          <ThemeSwitcher compact className="shrink-0" />
        </div>
      </header>
      <main className="mx-auto flex w-full max-w-[528px] flex-1 flex-col justify-center px-3 pt-4 pb-12 max-[360px]:px-1 sm:px-5">
        {remoteHostLabel && (
          <Button
            variant="ghost"
            icon={<ArrowLeft size={16} aria-hidden />}
            onClick={handleExitGuestMode}
            className="mb-3 min-h-11 self-start"
          >
            {t('join.back')}
          </Button>
        )}
        <section
          aria-labelledby="invite-title"
          className="rounded-2xl bg-surface p-5 shadow-card [overflow-wrap:anywhere] max-[360px]:px-3 sm:p-8"
        >
          <div className="flex items-center gap-3">
            <span className="flex size-12 shrink-0 items-center justify-center rounded-2xl bg-accent-soft text-accent-text">
              <Icon size={24} aria-hidden />
            </span>
            <div className="min-w-0">
              <h1
                id="invite-title"
                className="font-display text-2xl font-semibold leading-tight text-balance sm:text-[28px]"
              >
                {title}
              </h1>
              {host && (
                <p className="mt-1 text-sm text-ink-2">
                  {roomInfo?.title && title !== type && <>{type} · </>}
                  {t('call.host')} <bdi className="font-semibold text-ink">{host}</bdi>
                </p>
              )}
            </div>
          </div>

          {(hasKnownName || pending) && resolvedName && !loadingInfo && !failure && !declined && (
            <p className="mt-5 flex items-center gap-2 text-sm text-ink-2">
              <UserCheck size={17} aria-hidden className="shrink-0 text-live-text" />
              <span>{t('join.joiningAs', { name: resolvedName })}</span>
            </p>
          )}

          <div className="mt-6 border-t border-line pt-5">
            {loadingInfo && (
              <p role="status" className="flex items-center gap-2 text-sm text-ink-2">
                <Loader2 size={18} aria-hidden className="motion-safe:animate-spin" />
                {t('join.checking')}
              </p>
            )}
            {(pending || declined || failure) && (
              <div role={pending ? 'status' : 'alert'} className="flex items-start gap-3">
                <span className={pending ? 'mt-0.5 text-warn-text' : 'mt-0.5 text-danger-text'}>
                  {statusIcon}
                </span>
                <div>
                  <p className="font-semibold">
                    {t(
                      pending
                        ? 'join.waitingTitle'
                        : declined
                          ? 'join.declinedTitle'
                          : failure === 'invalid'
                            ? 'join.invalid'
                            : 'join.unreachable',
                    )}
                  </p>
                  <p className="mt-1 text-sm leading-relaxed text-ink-2">
                    {t(
                      pending
                        ? 'join.waitingBody'
                        : failure === 'unreachable'
                          ? 'join.retryHint'
                          : 'join.declinedBody',
                    )}
                  </p>
                </div>
              </div>
            )}
            {failure === 'unreachable' && (
              <Button
                variant="primary"
                block
                size="lg"
                className="mt-5"
                icon={<RefreshCw size={16} aria-hidden />}
                onClick={() => {
                  if (participantId) setFailure(null);
                  else setAttempt((n) => n + 1);
                }}
              >
                {t('common.retry')}
              </Button>
            )}
            {ready && (
              <form onSubmit={(e) => void handleJoin(e)} className="space-y-5">
                {!hasKnownName && (
                  <label className="block text-sm font-semibold">
                    {t('join.name')}
                    <input
                      id="guest-name"
                      type="text"
                      required
                      disabled={submitting}
                      autoComplete="name"
                      value={displayName}
                      onChange={(e) => setDisplayName(e.target.value)}
                      className="mt-2 h-12 w-full rounded-xl border border-line-strong bg-inset px-4 text-base font-normal focus:bg-surface"
                    />
                  </label>
                )}
                {requirePin ? (
                  <fieldset>
                    <legend className="text-sm font-semibold">{t('join.code')}</legend>
                    <div className="mt-2 grid grid-cols-[repeat(3,minmax(0,1fr))_4px_repeat(3,minmax(0,1fr))] items-center gap-1 max-[340px]:gap-0.5 sm:gap-2">
                      {PIN_SLOTS.slice(0, 3).map(digit)}
                      <span aria-hidden />
                      {PIN_SLOTS.slice(3, 6).map(digit)}
                    </div>
                    {error ? (
                      <p id="join-error" role="alert" className="mt-2 text-sm text-danger-text">
                        {t(error)}
                      </p>
                    ) : (
                      <p className="mt-2 text-[13px] text-ink-2">{t('join.codeHelp')}</p>
                    )}
                  </fieldset>
                ) : (
                  <p className="text-sm text-ink-2">{t('call.noCode')}</p>
                )}
                <Button
                  type="submit"
                  variant="primary"
                  size="lg"
                  block
                  disabled={submitting || (requirePin && pin.length !== 6) || !joinName}
                >
                  {submitting && (
                    <Loader2 size={18} aria-hidden className="motion-safe:animate-spin" />
                  )}
                  {submitting ? t('join.joining') : t('join.submit')}
                </Button>
              </form>
            )}
          </div>
        </section>
        <p className="mt-5 flex items-center justify-center gap-2 px-4 text-[13px] text-ink-2">
          <Lock size={14} aria-hidden className="shrink-0" />
          {t('join.footer')}
        </p>
      </main>
    </div>
  );
}
