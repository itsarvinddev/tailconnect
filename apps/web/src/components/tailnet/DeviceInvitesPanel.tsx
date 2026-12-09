import type { DeviceInvite } from '@tailassist/protocol';
import { Check, Copy, Link2, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../lib/api';

/**
 * One-click cross-tailnet sharing via Tailscale REST API v2 device-invites.
 *
 * Requires TAILASSIST_TS_API_KEY; without it the endpoints report 503 and the
 * panel says so instead of pretending to work.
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
    <section className="rounded-2xl border border-slate-800/80 bg-slate-900/70 p-6">
      <div className="flex items-center gap-2.5">
        <Link2 className="h-5 w-5 text-sky-400" />
        <div>
          <h3 className="text-base font-semibold text-white">Cross-tailnet sharing</h3>
          <p className="text-xs text-slate-400">
            Mint a Tailscale device-invite so a guest on another tailnet can reach this host without
            admin-console work.
          </p>
        </div>
      </div>

      {unavailable ? (
        <p className="mt-4 rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200">
          Device invites are disabled. Set <code className="font-mono">TAILASSIST_TS_API_KEY</code>{' '}
          and restart the host.
        </p>
      ) : (
        <>
          <div className="mt-4 flex flex-wrap items-end gap-2">
            <label className="flex-1 text-xs text-slate-400">
              Guest email (optional)
              <input
                type="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="guest@example.com"
                className="mt-1 w-full rounded-xl border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-white focus:border-sky-500 focus:outline-none"
              />
            </label>
            <label className="flex items-center gap-2 pb-2 text-xs text-slate-400">
              <input
                type="checkbox"
                checked={multiUse}
                onChange={(e) => setMultiUse(e.target.checked)}
                className="h-3.5 w-3.5 rounded border-slate-700 bg-slate-950"
              />
              Multi-use
            </label>
            <button
              type="button"
              disabled={busy}
              onClick={() => void create()}
              className="rounded-xl bg-sky-500 px-3 py-2 text-xs font-semibold text-slate-950 hover:bg-sky-400 disabled:opacity-50"
            >
              Create invite
            </button>
          </div>

          {invites.length > 0 && (
            <div className="mt-4 space-y-2">
              {invites.map((invite) => (
                <div
                  key={invite.id}
                  className="flex items-center justify-between gap-2 rounded-xl border border-slate-800 bg-slate-950/70 px-3 py-2 text-xs"
                >
                  <div className="min-w-0">
                    <p className="truncate font-mono text-slate-200">{invite.invite_url}</p>
                    <p className="text-[11px] text-slate-500">
                      {invite.accepted ? 'accepted' : 'pending'} ·{' '}
                      {new Date(invite.created_at).toLocaleString()}
                    </p>
                  </div>
                  <div className="flex shrink-0 items-center gap-1">
                    <button
                      type="button"
                      onClick={() => void copy(invite)}
                      aria-label="Copy invite link"
                      className="rounded-lg p-1.5 text-slate-400 hover:text-white"
                    >
                      {copiedId === invite.id ? (
                        <Check className="h-3.5 w-3.5 text-emerald-400" />
                      ) : (
                        <Copy className="h-3.5 w-3.5" />
                      )}
                    </button>
                    <button
                      type="button"
                      onClick={() => void revoke(invite.id)}
                      aria-label="Revoke invite"
                      className="rounded-lg p-1.5 text-rose-400 hover:text-rose-300"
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

      {notice && <p className="mt-3 text-xs text-slate-300">{notice}</p>}
    </section>
  );
}
