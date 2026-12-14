import type { ApprovalState, RoomInfoResponse } from '@tailassist/protocol';
import { ArrowLeft, Clock, Lock, ShieldAlert, UserCheck } from 'lucide-react';
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import glassLaptop from '../../assets/plates/glass-laptop.webp';
import glassMonitor from '../../assets/plates/glass-monitor.webp';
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
import { useTheme } from '../../lib/theme';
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
  const { t } = useI18n();
  const { palette } = useTheme();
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
        setError(err instanceof Error ? err.message : t('join.error'));
      } finally {
        setSubmitting(false);
      }
    },
    [roomId, token, roomInfo?.caller_known, knownIdentity, t],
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
            <div className="flex flex-1 items-center justify-center bg-stage p-8 text-sm text-ink-2">
              {t('join.opening')}
            </div>
          }
        >
          <SessionWorkspace viewerSession={viewerSession} onLeaveViewer={handleExitGuestMode} />
        </Suspense>
      </div>
    );
  }

  const host = roomInfo?.host_name || remoteHostLabel || t('join.theHost');
  const digitClass =
    'h-14 w-full rounded-2xl border border-line-strong bg-inset text-center font-display text-2xl font-semibold text-ink tabular-nums';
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
      onChange={(e) => handleDigitChange(slot, e.target.value)}
      onKeyDown={(e) => handleDigitKeyDown(slot, e)}
      onPaste={handleDigitPaste}
      aria-label={t('join.digit', { n: slot + 1 })}
      className={digitClass}
    />
  );

  return (
    <div className="flex h-dvh w-screen flex-col overflow-y-auto bg-canvas text-ink">
      <header className="flex shrink-0 items-center justify-between gap-3 px-5 py-4 md:px-8 [html[data-shell=mac]_&]:pt-9">
        <div className="flex min-w-0 items-center gap-2.5">
          <TailAssistLogo size={32} className="shrink-0" />
          <span className="font-display text-lg font-semibold">TailAssist</span>
        </div>
        <div className="flex items-center gap-2">
          <LanguageSwitcher />
          <ThemeSwitcher compact />
        </div>
      </header>

      <main className="mx-auto grid w-full max-w-[1080px] flex-1 items-center gap-12 px-6 pt-4 pb-12 md:px-8 lg:grid-cols-[minmax(0,400px)_minmax(0,1fr)]">
        <div className="mx-auto w-full max-w-[400px]">
          {remoteHostLabel && (
            <Button
              variant="ghost"
              size="sm"
              icon={<ArrowLeft size={16} aria-hidden="true" />}
              onClick={handleExitGuestMode}
              className="mb-6 -ml-3"
            >
              {t('join.back')}
            </Button>
          )}
          <h1 className="font-display text-[32px] leading-[1.15] font-semibold text-balance">
            {roomInfo?.title || t('join.title')}
          </h1>
          <p className="mt-3 text-[15px] leading-relaxed text-ink-2">
            {t(
              requirePin
                ? hasKnownName
                  ? 'join.codeKnown'
                  : 'join.codeAndName'
                : hasKnownName
                  ? 'join.connecting'
                  : 'join.nameOnly',
              { host },
            )}
          </p>

          {approvalState === 'pending_approval' ? (
            <div role="status" className="mt-8 flex gap-4 rounded-card bg-surface p-5">
              <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-warn-soft text-warn-text">
                <Clock size={20} aria-hidden="true" className="motion-safe:animate-pulse" />
              </span>
              <div className="min-w-0">
                <p className="font-semibold">{t('join.waitingTitle')}</p>
                <p className="mt-1 text-sm leading-relaxed text-ink-2">{t('join.waitingBody')}</p>
              </div>
            </div>
          ) : approvalState === 'revoked' ? (
            <div role="alert" className="mt-8 flex gap-4 rounded-card bg-danger-soft p-5">
              <ShieldAlert
                size={22}
                aria-hidden="true"
                className="mt-0.5 shrink-0 text-danger-text"
              />
              <div className="min-w-0">
                <p className="font-semibold">{t('join.declinedTitle')}</p>
                <p className="mt-1 text-sm leading-relaxed text-ink-2">{t('join.declinedBody')}</p>
              </div>
            </div>
          ) : loadingInfo ? (
            <p role="status" className="mt-8 text-sm text-ink-2">
              {t('join.checking')}
            </p>
          ) : (
            <form onSubmit={(e) => void handleJoin(e)} className="mt-8 space-y-5">
              {hasKnownName ? (
                <p className="flex items-center gap-2.5 text-[15px] text-ink-2">
                  <UserCheck size={18} aria-hidden="true" className="shrink-0 text-live-text" />
                  <span className="min-w-0 truncate">
                    {t('join.joiningAs', { name: resolvedName })}
                  </span>
                </p>
              ) : (
                <label className="block text-sm font-medium">
                  {t('join.name')}
                  <input
                    id="guest-name"
                    type="text"
                    required
                    autoComplete="name"
                    value={displayName}
                    onChange={(e) => setDisplayName(e.target.value)}
                    className="mt-2 h-12 w-full rounded-xl border border-line-strong bg-inset px-4 text-base font-normal"
                  />
                </label>
              )}

              {requirePin && (
                <fieldset>
                  <legend className="text-sm font-medium">{t('join.code')}</legend>
                  <div className="mt-2 grid grid-cols-[repeat(3,minmax(0,1fr))_8px_repeat(3,minmax(0,1fr))] items-center gap-2">
                    {PIN_SLOTS.slice(0, 3).map(digit)}
                    <span aria-hidden="true" />
                    {PIN_SLOTS.slice(3, 6).map(digit)}
                  </div>
                </fieldset>
              )}

              {error && (
                <p
                  role="alert"
                  className="rounded-xl bg-danger-soft px-4 py-3 text-sm text-danger-text"
                >
                  {error}
                </p>
              )}

              <Button
                type="submit"
                variant="primary"
                size="lg"
                block
                disabled={
                  submitting ||
                  (requirePin && pin.length !== 6) ||
                  (!hasKnownName && !displayName.trim())
                }
              >
                {submitting ? t('join.joining') : t('join.submit')}
              </Button>
            </form>
          )}

          <p className="mt-8 flex items-center gap-2 text-[13px] text-ink-2">
            <Lock size={14} aria-hidden="true" className="shrink-0" />
            {t('join.footer')}
          </p>
        </div>

        <img
          src={palette === 'dusk' || palette === 'ribbon' ? glassLaptop : glassMonitor}
          alt=""
          className="hidden aspect-[4/3] w-full rounded-[32px] object-cover lg:block"
        />
      </main>
    </div>
  );
}
