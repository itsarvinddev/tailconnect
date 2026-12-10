import type { DeviceInvite } from '@tailassist/protocol';
import { Check, Copy, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../lib/api';

/**
 * One-click cross-tailnet sharing via Tailscale REST API v2 device-invites.
 *
 * Requires TAILASSIST_TS_API_KEY; without it the endpoints report 503 and the
 * panel states this transparently.
 */
export function DeviceInvitesPanel() {
  const [invites, setInvites] = useState<DeviceInvite[]>([]);
  const [multiUse, setMultiUse] = useState(false);
  const [email, setEmail] = useState('');
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [copiedId, setCopiedId] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const res = await api.listDeviceInvites();
      setInvites(res.invites ?? []);
      setUnavailable(false);
    } catch (err) {
      setUnavailable(true);
      setNotice(err instanceof Error ? err.message : 'Device invites are unavailable');
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const create = async () => {
    if (busy) return;
    setBusy(true);
    setNotice(null);
    try {
      const invite = await api.createDeviceInvite({
        multi_use: multiUse,
        email: email.trim() || undefined,
      });
      setInvites((prev) => [invite, ...prev]);
      setEmail('');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Could not create the invite');
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (id: string) => {
    try {
      await api.deleteDeviceInvite(id);
      setInvites((prev) => prev.filter((invite) => invite.id !== id));
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Could not revoke the invite');
    }
  };

  const copy = async (invite: DeviceInvite) => {
    try {
      await navigator.clipboard.writeText(invite.invite_url);
      setCopiedId(invite.id);
      window.setTimeout(() => setCopiedId((c) => (c === invite.id ? null : c)), 1600);
    } catch {
      setNotice('Browser blocked clipboard write — select the link manually.');
    }
  };

  return (
    <section className="space-y-3 border-t border-line pt-5">
      <div>
        <h3 className="text-[13.5px] font-semibold text-ink">Cross-Tailnet Device Invites</h3>
        <p className="mt-0.5 text-xs text-ink-2">
          Mint a Tailscale device invite so a guest on another tailnet can reach this host without
          admin-console work.
        </p>
      </div>

      {unavailable ? (
        <p className="rounded-md bg-warn-soft px-3 py-2 text-xs text-warn-text">
          Device invites are disabled. Set{' '}
          <code className="font-mono font-medium">TAILASSIST_TS_API_KEY</code> and restart the host.
        </p>
      ) : (
        <>
          <div className="flex flex-wrap items-end gap-2.5">
            <label className="min-w-[200px] flex-1 text-xs font-medium text-ink-2">
              Guest email (optional)
              <input
                type="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="guest@example.com"
                className="mt-1.5 h-8 w-full rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
              />
            </label>
            <label className="flex h-8 cursor-pointer items-center gap-2 text-xs text-ink-2">
              <input
                type="checkbox"
                checked={multiUse}
                onChange={(e) => setMultiUse(e.target.checked)}
                className="h-3.5 w-3.5 rounded border-line-strong bg-inset accent-accent"
              />
              Multi-use
            </label>
            <button
              type="button"
              disabled={busy}
              onClick={() => void create()}
              className="ta-primary-shadow inline-flex h-8 items-center rounded-md bg-accent px-3 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
            >
              Create Invite
            </button>
          </div>

          {invites.length > 0 && (
            <div className="divide-y divide-line border-t border-line">
              {invites.map((invite) => (
                <div
                  key={invite.id}
                  className="flex items-center justify-between gap-3 py-2.5 text-xs"
                >
                  <div className="min-w-0">
                    <p className="truncate font-mono text-ink">{invite.invite_url}</p>
                    <p className="mt-0.5 text-[11px] text-ink-3">
                      {invite.accepted ? 'Accepted' : 'Pending'} ·{' '}
                      {new Date(invite.created_at).toLocaleString()}
                    </p>
                  </div>
                  <div className="flex shrink-0 items-center gap-1">
                    <button
                      type="button"
                      onClick={() => void copy(invite)}
                      aria-label="Copy invite link"
                      className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-3 transition hover:bg-surface hover:text-ink"
                    >
                      {copiedId === invite.id ? (
                        <Check className="h-3.5 w-3.5 text-live-text" />
                      ) : (
                        <Copy className="h-3.5 w-3.5" />
                      )}
                    </button>
                    <button
                      type="button"
                      onClick={() => void revoke(invite.id)}
                      aria-label="Revoke invite"
                      className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-3 transition hover:bg-danger-soft hover:text-danger-text"
                    >
                      <Trash2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </>
      )}

      {notice && !unavailable && <p className="text-xs text-ink-2">{notice}</p>}
    </section>
  );
}
