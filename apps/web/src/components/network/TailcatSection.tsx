import { Copy, ExternalLink, Link2, Radio, RefreshCw, ShieldCheck, Unplug } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import {
  api,
  type TailcatClientStatus,
  type TailcatHostStatus,
  type UpdateTailcatRequest,
} from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

const TAILCAT_ADDR_RE = /^tc[A-Za-z0-9_-]{20,}$/;

/**
 * Validates a Tailcat share address (`tc...` URL-safe base64 CBOR blob).
 */
export function validateTailcatAddress(raw: string): {
  valid: boolean;
  value: string;
} {
  const value = raw.trim();
  return {
    valid: TAILCAT_ADDR_RE.test(value),
    value,
  };
}

export interface TailcatSectionProps {
  /** When true, omits the outer section heading/border for embedding inside NetworkToolsPanel. */
  embedded?: boolean;
  /** Optional in-app connect callback (launches straight inside the current TailAssist window). */
  onConnectInApp?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string; label?: string },
  ) => Promise<void>;
}

export function TailcatSection({ embedded = false, onConnectInApp }: TailcatSectionProps) {
  const { t } = useHostI18n();
  const [host, setHost] = useState<TailcatHostStatus | null>(null);
  const [client, setClient] = useState<TailcatClientStatus | null>(null);
  const [busyHost, setBusyHost] = useState(false);
  const [busyClient, setBusyClient] = useState(false);
  const [derpInput, setDerpInput] = useState('');
  const [targetInput, setTargetInput] = useState('');
  const [message, setMessage] = useState('');
  const [errorMsg, setErrorMsg] = useState('');

  useEffect(() => {
    let active = true;
    void Promise.all([
      api.getTailcatStatus().catch(() => null),
      api.getTailcatClientStatus().catch(() => null),
    ]).then(([hostSt, clientSt]) => {
      if (!active) return;
      if (hostSt) {
        setHost(hostSt);
        if (hostSt.derp_map_url) setDerpInput(hostSt.derp_map_url);
      }
      if (clientSt) setClient(clientSt);
    });
    return () => {
      active = false;
    };
  }, []);

  // Poll live WireGuard peer / path status while Tailcat host or client is active.
  useEffect(() => {
    if (!host?.enabled && !client?.active) return;
    let active = true;
    const timer = window.setInterval(() => {
      if (host?.enabled) {
        void api
          .getTailcatStatus()
          .then((st) => {
            if (active) setHost(st);
          })
          .catch(() => {});
      }
      if (client?.active) {
        void api
          .getTailcatClientStatus()
          .then((st) => {
            if (active) setClient(st);
          })
          .catch(() => {});
      }
    }, 5000);
    return () => {
      active = false;
      window.clearInterval(timer);
    };
  }, [host?.enabled, client?.active]);

  const applyHostUpdate = useCallback(
    async (req: UpdateTailcatRequest, successMessage?: string) => {
      if (busyHost) return null;
      setBusyHost(true);
      setMessage('');
      setErrorMsg('');
      try {
        const updated = await api.updateTailcat(req);
        setHost(updated);
        if (successMessage) setMessage(successMessage);
        return updated;
      } catch (err) {
        setErrorMsg(err instanceof Error ? err.message : String(err));
        return null;
      } finally {
        setBusyHost(false);
      }
    },
    [busyHost],
  );

  const handleCopy = async (text: string, label: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setErrorMsg('');
      setMessage(label);
    } catch {
      setErrorMsg(t('host.clipboardDenied'));
    }
  };

  const handleConnect = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busyClient) return;
    const parsed = validateTailcatAddress(targetInput);
    if (!parsed.valid) {
      setErrorMsg(t('host.tailcatInvalidAddress'));
      return;
    }
    setBusyClient(true);
    setMessage('');
    setErrorMsg('');
    try {
      if (onConnectInApp && !derpInput.trim()) {
        await onConnectInApp(parsed.value);
        setTargetInput('');
        return;
      }
      const st = await api.connectTailcat({
        address: parsed.value,
        derp_map_url: derpInput.trim() || undefined,
      });
      setClient(st);
      setTargetInput('');
      setMessage(t('host.tailcatConnected'));
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyClient(false);
    }
  };

  const handleDisconnect = async () => {
    if (busyClient) return;
    setBusyClient(true);
    setMessage('');
    setErrorMsg('');
    try {
      const st = await api.connectTailcat({ disconnect: true });
      setClient(st);
      setMessage(t('host.tailcatDisconnected'));
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : String(err));
    } finally {
      setBusyClient(false);
    }
  };

  if (!host) return null;

  const targetCheck = validateTailcatAddress(targetInput);
  const requireApproval = host.require_approval ?? true;

  const content = (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          {!embedded ? (
            <h2 className="text-[14.5px] font-semibold text-ink">{t('host.tailcatTitle')}</h2>
          ) : (
            <h3 className="text-xs font-semibold text-ink">{t('host.tailcatTitle')}</h3>
          )}
          <p className="mt-0.5 text-xs text-ink-2">{t('host.tailcatDescription')}</p>
        </div>
        <span
          className={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2 py-0.5 font-mono text-[10.5px] ${
            host.enabled
              ? 'border-live/30 bg-live-soft text-live-text'
              : 'border-line-strong bg-surface text-ink-3'
          }`}
        >
          <Radio className="h-3 w-3" aria-hidden="true" />
          {host.enabled
            ? host.derp_region
              ? `${t('host.tailcatActive')} · ${host.derp_region}`
              : t('host.tailcatActive')
            : t('host.tailcatInactive')}
        </span>
      </div>

      {/* Access Mode: Guest Approval (safe for strangers) vs Unattended (own devices) */}
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-inset/60 px-3 py-2">
        <div className="flex items-center gap-2 text-xs text-ink-2">
          <ShieldCheck className="h-3.5 w-3.5 shrink-0 text-accent-text" aria-hidden="true" />
          <span>
            {requireApproval
              ? t('host.tailcatModeApprovalHint')
              : t('host.tailcatModeUnattendedHint')}
          </span>
        </div>
        <div className="inline-flex rounded-md border border-line-strong bg-surface p-0.5 text-[11px]">
          <button
            type="button"
            disabled={busyHost}
            onClick={() => void applyHostUpdate({ require_approval: true })}
            className={`rounded px-2 py-1 font-medium transition ${
              requireApproval ? 'bg-accent text-accent-ink' : 'text-ink-2 hover:text-ink'
            }`}
          >
            {t('host.tailcatModeApproval')}
          </button>
          <button
            type="button"
            disabled={busyHost}
            onClick={() => void applyHostUpdate({ require_approval: false, persist_key: true })}
            className={`rounded px-2 py-1 font-medium transition ${
              !requireApproval ? 'bg-accent text-accent-ink' : 'text-ink-2 hover:text-ink'
            }`}
          >
            {t('host.tailcatModeUnattended')}
          </button>
        </div>
      </div>

      {/* Host sharing actions */}
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          disabled={busyHost}
          className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
          onClick={() =>
            void applyHostUpdate({
              enabled: !host.enabled,
              derp_map_url: !host.enabled ? derpInput.trim() : undefined,
            })
          }
        >
          {host.enabled ? t('host.tailcatDisable') : t('host.tailcatEnable')}
        </button>

        {host.enabled && (
          <button
            type="button"
            disabled={busyHost}
            className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
            onClick={() => void applyHostUpdate({ rotate_address: true }, t('host.tailcatRotated'))}
          >
            <RefreshCw className="h-3 w-3 text-ink-3" aria-hidden="true" />
            {t('host.tailcatRotate')}
          </button>
        )}

        <input
          type="text"
          value={derpInput}
          onChange={(e) => setDerpInput(e.target.value)}
          placeholder={t('host.tailcatDerpPlaceholder')}
          aria-label={t('host.tailcatDerpPlaceholder')}
          className="h-8 min-w-44 flex-1 rounded-md border border-line bg-surface px-2.5 text-xs text-ink placeholder:text-ink-3"
        />
      </div>

      {/* Persist WireGuard address across restarts for unattended self-machines */}
      <label className="flex cursor-pointer items-center gap-2 text-xs text-ink-2">
        <input
          type="checkbox"
          checked={Boolean(host.persist_key)}
          disabled={busyHost}
          onChange={(e) => void applyHostUpdate({ persist_key: e.target.checked })}
          className="h-3.5 w-3.5 rounded border-line-strong accent-accent"
        />
        <span>{t('host.tailcatPersistKey')}</span>
      </label>

      {/* Active Tailcat share code + CLI command + peer path telemetry */}
      {host.enabled && host.address && (
        <div className="space-y-2 rounded-lg border border-line bg-canvas/50 p-3">
          <div className="flex flex-wrap items-center gap-2">
            <code className="min-w-0 flex-1 truncate font-mono text-[11px] text-ink">
              {host.address}
            </code>
            <button
              type="button"
              className="inline-flex h-7 shrink-0 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink hover:bg-surface-hover"
              onClick={() => void handleCopy(host.address ?? '', t('host.tailcatCopied'))}
            >
              <Copy className="h-3 w-3 text-ink-3" aria-hidden="true" />
              {t('host.tailcatCopyCode')}
            </button>
            {host.cli_command && (
              <button
                type="button"
                className="inline-flex h-7 shrink-0 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink hover:bg-surface-hover"
                onClick={() => void handleCopy(host.cli_command ?? '', t('host.tailcatCopied'))}
              >
                <Copy className="h-3 w-3 text-ink-3" aria-hidden="true" />
                {t('host.tailcatCopyCommand')}
              </button>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-2 text-[11px] text-ink-2">
            <span>{t('host.tailcatPeersCount', { count: String(host.connected_peers) })}</span>
            {host.peers.map((p) => (
              <span
                key={p.node_key}
                className="rounded-full border border-line bg-surface px-2 py-0.5 font-mono text-[10.5px]"
              >
                {p.path === 'direct'
                  ? `${t('host.tailcatDirectPath')} (${p.direct_addr || p.node_key})`
                  : `${t('host.tailcatRelayPath')} (${p.relay || p.node_key})`}
              </span>
            ))}
          </div>
        </div>
      )}

      {/* Outbound connect to another host's tc... address */}
      <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => void handleConnect(e)}>
        <Link2 className="h-3.5 w-3.5 shrink-0 text-ink-3" aria-hidden="true" />
        <input
          type="text"
          value={targetInput}
          onChange={(e) => setTargetInput(e.target.value)}
          placeholder={t('host.tailcatConnectPlaceholder')}
          aria-label={t('host.tailcatConnectPlaceholder')}
          className="h-8 min-w-52 flex-1 rounded-md border border-line bg-surface px-2.5 font-mono text-xs text-ink placeholder:font-sans placeholder:text-ink-3"
        />
        <button
          type="submit"
          disabled={busyClient || !targetCheck.valid}
          className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
        >
          {t('host.tailcatConnect')}
        </button>
      </form>

      {client?.active && client.local_url && (
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-live/30 bg-live-soft/50 px-3 py-2 text-xs">
          <div className="min-w-0">
            <span className="font-medium text-ink">{client.local_url}</span>
            <span className="ml-2 font-mono text-[11px] text-ink-2">
              {client.path === 'direct' ? t('host.tailcatDirectPath') : t('host.tailcatRelayPath')}
              {typeof client.latency_ms === 'number' && client.latency_ms > 0
                ? ` · ${client.latency_ms}ms`
                : ''}
            </span>
          </div>
          <div className="flex items-center gap-2">
            <a
              href={client.local_url}
              target="_blank"
              rel="noopener noreferrer"
              className="inline-flex h-7 items-center gap-1 rounded border border-line-strong bg-surface px-2.5 text-[11px] font-medium text-ink hover:bg-surface-hover"
            >
              <ExternalLink className="h-3 w-3" aria-hidden="true" />
              {t('host.tailcatOpenRemote')}
            </a>
            <button
              type="button"
              disabled={busyClient}
              onClick={() => void handleDisconnect()}
              className="inline-flex h-7 items-center gap-1 rounded border border-danger/40 bg-danger-soft px-2.5 text-[11px] font-medium text-danger-text hover:bg-danger hover:text-white disabled:opacity-50"
            >
              <Unplug className="h-3 w-3" aria-hidden="true" />
              {t('host.tailcatDisconnect')}
            </button>
          </div>
        </div>
      )}

      {message && (
        <p role="status" className="text-xs text-live-text">
          {message}
        </p>
      )}
      {errorMsg && (
        <p role="alert" className="text-xs text-danger-text">
          {errorMsg}
        </p>
      )}
    </div>
  );

  if (embedded) {
    return <div className="border-t border-line pt-3">{content}</div>;
  }

  return <section className="space-y-3 border-t border-line pt-5">{content}</section>;
}
