import type { ApprovalState } from '@tailassist/protocol';
import { Clock, KeyRound, ShieldAlert, ShieldCheck, UserCheck } from 'lucide-react';
import { useEffect, useState } from 'react';
import { api } from '../../lib/api';
import { SignalingSocket } from '../../lib/ws';
import { RemoteSessionPanel } from '../session/RemoteSessionPanel';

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

  // Listen live on WebSocket while waiting for Host Approval Gate decision.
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
        display_name: displayName.trim() || 'Browser Guest',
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

  if (participantId && approvalState === 'approved') {
    return (
      <div className="space-y-4">
        <div className="flex items-center justify-between rounded-xl border border-emerald-500/30 bg-emerald-500/10 px-4 py-2.5 text-xs text-emerald-200">
          <span className="inline-flex items-center gap-2">
            <UserCheck className="h-4 w-4 text-emerald-400" />
            Approved by host — connected as <span className="font-mono">{participantId}</span>
          </span>
          <button
            type="button"
            onClick={onExitGuestMode}
            className="text-slate-300 underline hover:text-white"
          >
            Leave Session
          </button>
        </div>
        <RemoteSessionPanel
          guestSession={{
            roomId,
            participantId,
            token,
          }}
        />
      </div>
    );
  }

  return (
    <div className="mx-auto max-w-md rounded-2xl border border-slate-800 bg-slate-900/80 p-6">
      <div className="flex items-center gap-3">
        <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-sky-500/15 ring-1 ring-sky-500/40">
          <KeyRound className="h-5 w-5 text-sky-400" />
        </div>
        <div>
          <h2 className="text-base font-semibold text-white">Join TailAssist Room</h2>
          <p className="font-mono text-xs text-slate-400">{roomId}</p>
        </div>
      </div>

      {approvalState === 'pending_approval' ? (
        <div className="mt-6 space-y-3 rounded-xl border border-amber-500/30 bg-amber-500/10 p-4 text-center">
          <Clock className="mx-auto h-7 w-7 animate-pulse text-amber-400" />
          <p className="text-sm font-semibold text-amber-100">Waiting for Host Approval Gate</p>
          <p className="text-xs text-amber-200/80">
            Your room token and 6-digit PIN were verified. WebRTC will connect automatically the
            moment the host clicks Approve.
          </p>
        </div>
      ) : approvalState === 'revoked' ? (
        <div className="mt-6 space-y-3 rounded-xl border border-rose-500/30 bg-rose-500/10 p-4 text-center">
          <ShieldAlert className="mx-auto h-7 w-7 text-rose-400" />
          <p className="text-sm font-semibold text-rose-100">Access Denied or Revoked</p>
          <p className="text-xs text-rose-200/80">
            The host declined or ended your session. Ask the host for a new room link and PIN.
          </p>
        </div>
      ) : (
        <form onSubmit={handleJoin} className="mt-5 space-y-4">
          <div>
            <label htmlFor="guest-name" className="block text-xs font-medium text-slate-300">
              Your Display Name
            </label>
            <input
              id="guest-name"
              type="text"
              required
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="e.g. Alex (Support)"
              className="mt-1.5 w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 text-sm text-white focus:border-sky-500 focus:outline-none"
            />
          </div>

          <div>
            <label htmlFor="guest-pin" className="block text-xs font-medium text-slate-300">
              6-Digit Room PIN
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
              className="mt-1.5 w-full rounded-xl border border-slate-700 bg-slate-950 px-3.5 py-2.5 font-mono text-lg tracking-[0.4em] text-amber-300 focus:border-sky-500 focus:outline-none"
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
            className="inline-flex w-full items-center justify-center gap-2 rounded-xl bg-sky-500 px-4 py-2.5 text-sm font-semibold text-slate-950 transition hover:bg-sky-400 disabled:opacity-50"
          >
            <ShieldCheck className="h-4 w-4" />
            {submitting ? 'Verifying PIN...' : 'Request Entry'}
          </button>
        </form>
      )}
    </div>
  );
}
