import type { ApprovalState } from '@tailassist/protocol';
import { Clock, KeyRound, ShieldAlert, ShieldCheck } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import { api } from '../../lib/api';
import { SignalingSocket } from '../../lib/ws';
import { SessionWorkspace } from '../session/SessionWorkspace';

interface GuestJoinViewProps {
  roomId: string;
  token: string;
  onExitGuestMode: () => void;
}

export function GuestJoinView({ roomId, token, onExitGuestMode }: GuestJoinViewProps) {
  const [displayName, setDisplayName] = useState('');
  const [pin, setPin] = useState('');
  const [participantId, setParticipantId] = useState<string | null>(null);
  const [approvalState, setApprovalState] = useState<ApprovalState | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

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
            setApprovalState(payload.participant.approval_state);
          }
        }
      },
    });
    sock.connect();
    return () => sock.close();
  }, [roomId, token, participantId, approvalState]);

  const handleJoin = async (e: React.FormEvent) => {
    e.preventDefault();
    setSubmitting(true);
    setError(null);
    try {
      const resp = await api.requestJoin(roomId, {
        token,
        pin: pin.trim(),
        display_name: displayName.trim() || 'Guest',
        role: 'guest',
      });
      setParticipantId(resp.participant.id);
      setApprovalState(resp.participant.approval_state);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Unable to join room');
    } finally {
      setSubmitting(false);
    }
  };

  const viewerSession = useMemo(() => {
    if (!participantId || approvalState !== 'approved') return null;
    return {
      roomId,
      participantId,
      token,
      displayName: displayName.trim() || 'Guest',
    };
  }, [roomId, participantId, token, approvalState, displayName]);

  if (viewerSession) {
    return <SessionWorkspace viewerSession={viewerSession} onLeaveViewer={onExitGuestMode} />;
  }

  return (
    <div className="mx-auto mt-10 max-w-sm rounded-3xl border border-slate-800 bg-slate-900/80 p-7">
      <div className="flex items-center gap-3">
        <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-sky-500/15 ring-1 ring-sky-500/40">
          <KeyRound className="h-5 w-5 text-sky-400" />
        </div>
        <div>
          <h2 className="text-base font-semibold text-white">Join Session</h2>
          <p className="text-xs text-slate-400">Enter the 6-digit PIN from the host</p>
        </div>
      </div>

      {approvalState === 'pending_approval' ? (
        <div className="mt-6 space-y-2.5 rounded-2xl border border-amber-500/30 bg-amber-500/10 p-5 text-center">
          <Clock className="mx-auto h-7 w-7 animate-pulse text-amber-400" />
          <p className="text-sm font-semibold text-amber-100">Waiting for host approval</p>
          <p className="text-xs text-amber-200/80">
            The screen will open automatically as soon as the host clicks Allow.
          </p>
        </div>
      ) : approvalState === 'revoked' ? (
        <div className="mt-6 space-y-2.5 rounded-2xl border border-rose-500/30 bg-rose-500/10 p-5 text-center">
          <ShieldAlert className="mx-auto h-7 w-7 text-rose-400" />
          <p className="text-sm font-semibold text-rose-100">Session declined or ended</p>
          <p className="text-xs text-rose-200/80">Ask the host for a new link and PIN.</p>
        </div>
      ) : (
        <form onSubmit={handleJoin} className="mt-5 space-y-4">
          <div>
            <label htmlFor="guest-name" className="block text-xs font-medium text-slate-300">
              Your Name
            </label>
            <input
              id="guest-name"
              type="text"
              required
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="e.g. Arvind"
              className="mt-1.5 w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-sm text-white focus:border-sky-500 focus:outline-none"
            />
          </div>

          <div>
            <label htmlFor="guest-pin" className="block text-xs font-medium text-slate-300">
              6-Digit PIN
            </label>
            <input
              id="guest-pin"
              type="text"
              inputMode="numeric"
              maxLength={6}
              required
              value={pin}
              onChange={(e) => setPin(e.target.value.replace(/\D/g, '').slice(0, 6))}
              placeholder="000000"
              className="mt-1.5 w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-center font-mono text-xl tracking-[0.4em] text-amber-300 focus:border-sky-500 focus:outline-none"
            />
          </div>

          {error && (
            <div className="rounded-xl border border-rose-500/30 bg-rose-500/10 px-3.5 py-2.5 text-xs text-rose-200">
              {error}
            </div>
          )}

          <button
            type="submit"
            disabled={submitting || pin.length !== 6}
            className="inline-flex w-full items-center justify-center gap-2 rounded-2xl bg-sky-500 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
          >
            <ShieldCheck className="h-4 w-4" />
            {submitting ? 'Joining...' : 'Join Session'}
          </button>
        </form>
      )}
    </div>
  );
}
