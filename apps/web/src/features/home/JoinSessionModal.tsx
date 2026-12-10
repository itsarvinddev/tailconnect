import type { ApprovalState } from '@tailassist/protocol';
import { ArrowRight, Globe, Laptop, Link2, X } from 'lucide-react';
import { useState } from 'react';
import { api } from '../../lib/api';
import {
  buildRemoteProxyPrefix,
  isSameBrowserOrigin,
  parseJoinTarget,
  setApiBasePath,
} from '../../lib/remoteTarget';

export type JoinModalResult =
  | {
      kind: 'desktop_room';
      proxyPrefix: string;
      hostLabel: string;
      roomId: string;
      token: string;
      pin?: string;
      participantId?: string;
      approvalState?: ApprovalState;
      displayName?: string;
    }
  | {
      kind: 'b2b_room';
      roomId: string;
      token: string;
      signalBaseURL?: string;
      pin?: string;
    }
  | {
      kind: 'b2b_code';
      offerCode: string;
    };

interface JoinSessionModalProps {
  hasLocalAgent: boolean;
  displayName?: string;
  onClose: () => void;
  onResolved: (result: JoinModalResult) => void;
}

export function JoinSessionModal({
  hasLocalAgent,
  displayName,
  onClose,
  onResolved,
}: JoinSessionModalProps) {
  const [input, setInput] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    const parsed = parseJoinTarget(input);
    if (!parsed) {
      setError('Paste a TailAssist invite link, Tailscale hostname/IP, or TA-P2P-OFFER code.');
      return;
    }

    if (parsed.kind === 'b2b_room') {
      onResolved({
        kind: 'b2b_room',
        roomId: parsed.roomId,
        token: parsed.token,
        signalBaseURL: parsed.signalBaseURL,
        pin: parsed.pin,
      });
      return;
    }

    if (parsed.kind === 'b2b_code') {
      if (parsed.role !== 'offer') {
        setError('To join a Browser P2P session, paste the host’s TA-P2P-OFFER code.');
        return;
      }
      onResolved({ kind: 'b2b_code', offerCode: parsed.code });
      return;
    }

    if (parsed.kind === 'desktop_room') {
      if (isSameBrowserOrigin(parsed.scheme, parsed.host)) {
        onResolved({
          kind: 'desktop_room',
          proxyPrefix: '',
          hostLabel: parsed.host,
          roomId: parsed.roomId,
          token: parsed.token,
          pin: parsed.pin,
        });
        return;
      }
      if (!hasLocalAgent) {
        // Standalone browser without local Desktop App proxy -> navigate directly to remote host URL.
        const dest = new URL(`${parsed.scheme}://${parsed.host}/`);
        dest.searchParams.set('room', parsed.roomId);
        dest.searchParams.set('token', parsed.token);
        window.location.href = dest.toString();
        return;
      }
      // Desktop App -> Desktop App via same-origin tsnet-aware /api/remote/{scheme}/{host} proxy!
      setBusy(true);
      try {
        const probe = await api.probeRemoteHost(`${parsed.scheme}://${parsed.host}`);
        const proxyPrefix =
          probe.reachable && probe.proxy_prefix
            ? probe.proxy_prefix
            : buildRemoteProxyPrefix(parsed.scheme, parsed.host);
        onResolved({
          kind: 'desktop_room',
          proxyPrefix,
          hostLabel: parsed.host,
          roomId: parsed.roomId,
          token: parsed.token,
          pin: parsed.pin,
        });
      } catch {
        onResolved({
          kind: 'desktop_room',
          proxyPrefix: buildRemoteProxyPrefix(parsed.scheme, parsed.host),
          hostLabel: parsed.host,
          roomId: parsed.roomId,
          token: parsed.token,
          pin: parsed.pin,
        });
      } finally {
        setBusy(false);
      }
      return;
    }

    // Bare Tailscale hostname / IP (App-to-App direct in-app TeamViewer connect)
    if (parsed.kind === 'direct_host') {
      if (!hasLocalAgent) {
        const url = /^https?:\/\//i.test(parsed.target)
          ? parsed.target
          : `https://${parsed.target}`;
        window.open(url, '_blank', 'noopener,noreferrer');
        onClose();
        return;
      }
      setBusy(true);
      try {
        const probe = await api.probeRemoteHost(parsed.target);
        if (!probe.reachable || !probe.proxy_prefix) {
          setError(
            probe.error
              ? `Could not reach ${parsed.target} (${probe.error}). Make sure TailAssist is running on that computer.`
              : `Could not reach TailAssist on ${parsed.target}. Make sure TailAssist is running there.`,
          );
          return;
        }
        setApiBasePath(probe.proxy_prefix);
        try {
          const resp = await api.directConnect({
            display_name: displayName?.trim() || 'Remote Peer',
          });
          if (!resp.room_id || !resp.token) {
            throw new Error('Remote host returned an incomplete session response.');
          }
          onResolved({
            kind: 'desktop_room',
            proxyPrefix: probe.proxy_prefix,
            hostLabel: probe.target || parsed.target,
            roomId: resp.room_id,
            token: resp.token,
            pin: resp.pin,
            participantId: resp.participant.id,
            approvalState: resp.participant.approval_state,
            displayName: resp.participant.display_name,
          });
        } catch (connErr) {
          setApiBasePath('');
          throw connErr;
        }
      } catch (err) {
        setError(err instanceof Error ? err.message : `Unable to reach ${parsed.target}`);
      } finally {
        setBusy(false);
      }
    }
  };

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Join Remote Session"
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/55 p-4 backdrop-blur-xs"
    >
      <div className="w-full max-w-lg rounded-xl border border-line-strong bg-surface p-5 shadow-2xl">
        <div className="flex items-start justify-between gap-3">
          <div>
            <h2 className="text-[15px] font-semibold tracking-tight text-ink">
              Join a Remote Session
            </h2>
            <p className="mt-0.5 text-xs text-ink-2">
              Works across Desktop App ↔ Desktop App, Desktop App ↔ Browser, and Browser ↔ Browser.
            </p>
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close join dialog"
            className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-3 transition hover:bg-surface-hover hover:text-ink"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <form onSubmit={(e) => void handleSubmit(e)} className="mt-4 space-y-3">
          <div>
            <label htmlFor="join-target-input" className="block text-xs font-medium text-ink-2">
              Invite link, Tailscale machine, or P2P code
            </label>
            <div className="relative mt-1">
              <Link2 className="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-ink-3" />
              <input
                id="join-target-input"
                type="text"
                value={input}
                onChange={(e) => setInput(e.target.value)}
                placeholder="https://host.ts.net/?room=...&token=... or TA-P2P-OFFER-..."
                className="h-9 w-full rounded-md border border-line-strong bg-inset pr-3 pl-9 font-mono text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
              />
            </div>
          </div>

          {error && (
            <div className="rounded-md border border-danger/30 bg-danger-soft px-3 py-2 text-xs text-danger-text">
              {error}
            </div>
          )}

          <div className="grid grid-cols-2 gap-2 rounded-lg border border-line bg-rail p-2.5 text-[11px] text-ink-2">
            <div className="flex items-start gap-2">
              <Laptop className="mt-0.5 h-3.5 w-3.5 shrink-0 text-accent-text" />
              <span>
                <strong className="text-ink">App ↔ App / Browser:</strong> Paste any host invite
                link to connect in-app over WireGuard.
              </span>
            </div>
            <div className="flex items-start gap-2">
              <Globe className="mt-0.5 h-3.5 w-3.5 shrink-0 text-accent-text" />
              <span>
                <strong className="text-ink">Browser ↔ Browser:</strong> Paste a{' '}
                <code>?b2b=...</code> link or <code>TA-P2P-OFFER-...</code> code.
              </span>
            </div>
          </div>

          <div className="flex items-center justify-end gap-2 pt-1">
            <button
              type="button"
              onClick={onClose}
              className="inline-flex h-8 items-center rounded-md border border-line-strong bg-canvas px-3 text-xs font-medium text-ink-2 hover:bg-surface-hover hover:text-ink"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={busy || !input.trim()}
              className="ta-primary-shadow inline-flex h-8 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
            >
              {busy ? 'Connecting…' : 'Continue'}
              <ArrowRight className="h-3.5 w-3.5" />
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
