import { useEffect, useState } from 'react';
import { resolveApiPath } from '../../lib/remoteTarget';

type DirectStatus = { enabled: boolean; urls: string[]; certificate_sha256?: string };
type WakeTarget = { id: string; name: string; online: boolean };
async function request<T>(path: string, body?: unknown): Promise<T> {
  const res = await fetch(
    resolveApiPath(path),
    body === undefined
      ? undefined
      : {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify(body),
        },
  );
  const data = await res.json();
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  return data as T;
}

export function NetworkToolsPanel() {
  const [direct, setDirect] = useState<DirectStatus | null>(null);
  const [targets, setTargets] = useState<WakeTarget[]>([]);
  const [target, setTarget] = useState('');
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  useEffect(() => {
    let active = true;
    void request<DirectStatus>('/api/network/direct')
      .then((s) => {
        if (active) setDirect(s);
      })
      .catch(() => {});
    void request<{ targets: WakeTarget[] }>('/api/wake/targets')
      .then((s) => {
        if (active) setTargets(s.targets);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, []);
  const wake = async (peer: string) => {
    if (!peer.trim() || busy) return;
    setBusy(true);
    setMessage('');
    try {
      const res = await request<{ via: string }>(
        '/api/wake',
        peer.includes(':') || (peer.includes('-') && /^[\da-f-]+$/i.test(peer))
          ? { mac: peer }
          : { peer },
      );
      setMessage(`Wake packet sent via ${res.via}. The device must support Wake-on-LAN.`);
    } catch (e) {
      setMessage(e instanceof Error ? e.message : 'Unable to send wake packet');
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="space-y-3 border-t border-line px-6 py-4">
      <h2 className="text-sm font-semibold text-ink">LAN / VPN and Wake-on-LAN</h2>
      {direct && (
        <div className="space-y-2">
          <p className="text-xs text-ink-2">
            Connect over your LAN or VPN with a private HTTPS link. Anyone with this link can
            control this host. Verify the certificate fingerprint on first connection.
          </p>
          <button
            type="button"
            disabled={busy}
            className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
            onClick={() => {
              setBusy(true);
              setMessage('');
              void request<DirectStatus>('/api/network/direct', { enabled: !direct.enabled })
                .then(setDirect)
                .catch((e) => setMessage(String(e)))
                .finally(() => setBusy(false));
            }}
          >
            {direct.enabled ? 'Disable Direct Network' : 'Enable Direct Network'}
          </button>
          {direct.enabled && (
            <>
              {direct.urls.map((url) => (
                <div key={url} className="flex items-center gap-2">
                  <span className="min-w-0 flex-1 truncate font-mono text-xs text-ink-2">
                    {new URL(url).origin}
                  </span>
                  <button
                    type="button"
                    className="text-xs text-accent-text"
                    onClick={() => {
                      void navigator.clipboard
                        .writeText(url)
                        .then(() => setMessage('Private link copied.'))
                        .catch(() => setMessage('Clipboard access denied.'));
                    }}
                  >
                    Copy private link
                  </button>
                </div>
              ))}
              <p className="break-all font-mono text-[10px] text-ink-3">
                Certificate SHA-256: {direct.certificate_sha256}
              </p>
            </>
          )}
        </div>
      )}
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          void wake(target);
        }}
      >
        <label htmlFor="wake-target" className="text-xs text-ink-2">
          Wake a device
        </label>
        <input
          id="wake-target"
          value={target}
          onChange={(e) => setTarget(e.target.value)}
          placeholder="Peer name or MAC address"
          className="min-w-48 flex-1 rounded border border-line bg-surface px-2 py-1.5 text-xs"
        />
        <button
          type="submit"
          disabled={busy || !target.trim()}
          className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
        >
          Send wake packet
        </button>
      </form>
      {targets
        .filter((p) => !p.online)
        .map((p) => (
          <button
            key={p.id}
            type="button"
            disabled={busy}
            className="mr-2 text-xs text-accent-text"
            onClick={() => void wake(p.id)}
          >
            Wake {p.name || p.id}
          </button>
        ))}
      {message && (
        <p role="status" className="text-xs text-ink-2">
          {message}
        </p>
      )}
    </section>
  );
}
