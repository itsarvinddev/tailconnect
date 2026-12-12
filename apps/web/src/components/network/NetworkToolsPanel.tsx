import { lazy, Suspense, useEffect, useState } from 'react';
import { useHostI18n } from '../../lib/i18n';
import { resolveApiPath } from '../../lib/remoteTarget';

const DirectNetworkSection = lazy(() =>
  import('./DirectNetworkSection').then((m) => ({ default: m.DirectNetworkSection })),
);
const TailcatSection = lazy(() =>
  import('./TailcatSection').then((m) => ({ default: m.TailcatSection })),
);

type WakeTarget = { id?: string; mac?: string; name: string; online: boolean };

/**
 * Normalizes colon, dash, or Cisco dot-separated MAC addresses to canonical
 * uppercase colon-separated form. Rejects mixed separators so hostnames are
 * never misclassified as MAC addresses.
 */
export function normalizeWakeMAC(input: string): string | null {
  const trimmed = input.trim();
  if (
    !/^(?:[\da-f]{2}:){5}[\da-f]{2}$/i.test(trimmed) &&
    !/^(?:[\da-f]{2}-){5}[\da-f]{2}$/i.test(trimmed) &&
    !/^[\da-f]{4}\.[\da-f]{4}\.[\da-f]{4}$/i.test(trimmed)
  ) {
    return null;
  }
  const hex = trimmed.replace(/[:.-]/g, '').toUpperCase();
  return hex.match(/.{2}/g)?.join(':') ?? null;
}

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
  const data = (await res.json().catch(() => null)) as { error?: string } | null;
  if (!res.ok) throw new Error(data?.error || `HTTP ${res.status}`);
  if (data === null) throw new Error(`Invalid JSON response (HTTP ${res.status})`);
  return data as T;
}

export interface NetworkToolsPanelProps {
  onConnectTailcat?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string; label?: string },
  ) => Promise<void>;
}

export function NetworkToolsPanel({ onConnectTailcat }: NetworkToolsPanelProps = {}) {
  const { t } = useHostI18n();
  const [targets, setTargets] = useState<WakeTarget[]>([]);
  const [target, setTarget] = useState('');
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');
  useEffect(() => {
    let active = true;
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
    const trimmed = peer.trim();
    if (!trimmed || busy) return;
    setBusy(true);
    setMessage('');
    try {
      const normalizedMac = normalizeWakeMAC(trimmed);
      const res = await request<{ via: string }>(
        '/api/wake',
        normalizedMac ? { mac: normalizedMac } : { peer: trimmed },
      );
      setMessage(t('host.wakeSent', { via: res.via }));
    } catch (e) {
      setMessage(e instanceof Error ? e.message : t('host.wakeFailed'));
    } finally {
      setBusy(false);
    }
  };
  return (
    <section className="space-y-3 border-t border-line px-6 py-4">
      <h2 className="text-sm font-semibold text-ink">{t('host.networkTools')}</h2>
      <Suspense fallback={null}>
        <DirectNetworkSection embedded />
      </Suspense>
      <Suspense fallback={null}>
        <TailcatSection embedded onConnectInApp={onConnectTailcat} />
      </Suspense>
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          void wake(target);
        }}
      >
        <label htmlFor="wake-target" className="text-xs text-ink-2">
          {t('host.wakeDevice')}
        </label>
        <input
          id="wake-target"
          value={target}
          onChange={(e) => setTarget(e.target.value)}
          placeholder={t('host.wakePlaceholder')}
          className="min-w-48 flex-1 rounded border border-line bg-surface px-2 py-1.5 text-xs"
        />
        <button
          type="submit"
          disabled={busy || !target.trim()}
          className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
        >
          {t('host.sendWakePacket')}
        </button>
      </form>
      {targets
        .filter((p) => !p.online)
        .map((p, idx) => {
          const wakeTarget = p.id || p.mac || p.name;
          if (!wakeTarget) return null;
          return (
            <button
              key={p.id || p.mac || `${p.name}-${idx}`}
              type="button"
              disabled={busy}
              className="mr-2 text-xs text-accent-text"
              onClick={() => void wake(wakeTarget)}
            >
              {t('host.wakeNamedDevice', { name: p.name || wakeTarget })}
            </button>
          );
        })}
      {message && (
        <p role="status" className="text-xs text-ink-2">
          {message}
        </p>
      )}
    </section>
  );
}
