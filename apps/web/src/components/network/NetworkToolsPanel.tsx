import { lazy, Suspense, useState } from 'react';
import { useHostI18n } from '../../lib/i18n';
import { resolveApiPath } from '../../lib/remoteTarget';
import { ActionError } from '../ui/ActionError';
import { Button } from '../ui/Button';
import { fieldClass, panelTitleClass } from '../ui/SettingRow';
import { useSettingsData } from '../ui/useSettingsData';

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
  if (!res.ok || data === null) throw new Error(data?.error || String(res.status));
  return data as T;
}

async function readWakeTargets() {
  const { targets } = await request<{ targets: WakeTarget[] }>('/api/wake/targets');
  return (targets ?? []).filter(
    (target) => !target.online && (target.id || target.mac || target.name),
  );
}

export interface NetworkToolsPanelProps {
  showTitle?: boolean;
  onConnectTailcat?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string; label?: string },
  ) => Promise<void>;
}

export function NetworkToolsPanel({
  onConnectTailcat,
  showTitle = true,
}: NetworkToolsPanelProps = {}) {
  const { t } = useHostI18n();
  const { value: targets = [], loading, failed, refresh } = useSettingsData(readWakeTargets);
  const [error, setError] = useState<unknown>(null);
  const [target, setTarget] = useState('');
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState('');

  const wake = async (peer: string) => {
    const trimmed = peer.trim();
    if (!trimmed || busy) return;
    setBusy(true);
    setMessage('');
    setError(null);
    try {
      const normalizedMac = normalizeWakeMAC(trimmed);
      const res = await request<{ via: string }>(
        '/api/wake',
        normalizedMac ? { mac: normalizedMac } : { peer: trimmed },
      );
      setMessage(t('host.wakeSent', { via: res.via }));
    } catch (e) {
      setError(e ?? true);
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="@container min-w-0 space-y-5 text-sm text-ink [overflow-wrap:anywhere] [&_button]:max-w-full [&_button]:whitespace-normal [&_button]:h-auto [&_button]:min-h-10 pointer-coarse:[&_button]:min-h-11 motion-reduce:[&_button]:transition-none">
      {showTitle && <h2 className={panelTitleClass}>{t('host.networkTools')}</h2>}
      <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
        <DirectNetworkSection embedded />
      </Suspense>
      <Suspense fallback={<p role="status">{t('common.loading')}</p>}>
        <TailcatSection embedded onConnectInApp={onConnectTailcat} />
      </Suspense>
      <form
        className="flex flex-wrap items-center gap-2 border-t border-line pt-5"
        onSubmit={(event) => {
          event.preventDefault();
          void wake(target);
        }}
      >
        <label htmlFor="wake-target" className="mb-1 w-full font-display text-lg font-bold">
          {t('host.wakeDevice')}
        </label>
        <input
          id="wake-target"
          value={target}
          onChange={(event) => setTarget(event.target.value)}
          placeholder={t('host.wakePlaceholder')}
          className={`${fieldClass} flex-[1_1_14rem] tabular-nums`}
        />
        <Button type="submit" disabled={busy || !target.trim()}>
          {busy ? t('common.loading') : t('host.sendWakePacket')}
        </Button>
      </form>
      {failed ? (
        <ActionError message={t('settings.loadError')} retry={refresh} />
      ) : loading ? (
        <p role="status">{t('common.loading')}</p>
      ) : targets.length === 0 ? (
        <p className="text-ink-2">{t('settings.noWake')}</p>
      ) : (
        <div className="flex flex-wrap gap-2">
          {targets.map((p) => {
            const wakeTarget = p.id || p.mac || p.name;
            return (
              <Button key={wakeTarget} disabled={busy} onClick={() => wake(wakeTarget)}>
                {t('host.wakeNamedDevice', { name: p.name || wakeTarget })}
              </Button>
            );
          })}
        </div>
      )}
      {error !== null && <ActionError message={t('settings.wakeError')} detail={error} />}
      {message && (
        <p role="status" className="text-live-text">
          {message}
        </p>
      )}
    </section>
  );
}
