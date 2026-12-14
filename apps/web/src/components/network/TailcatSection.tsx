import { Copy, ExternalLink, RefreshCw, Unplug } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api, type UpdateTailcatRequest } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { ActionError } from '../ui/ActionError';
import { Button, buttonClass } from '../ui/Button';
import { Segmented } from '../ui/Segmented';
import { fieldClass, SettingRow, SettingsGroup } from '../ui/SettingRow';
import { Switch } from '../ui/Switch';
import { useSettingsData } from '../ui/useSettingsData';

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
  const {
    value: host,
    setValue: setHost,
    failed: hostFailed,
    refresh: refreshHost,
  } = useSettingsData(api.getTailcatStatus);
  const {
    value: client,
    setValue: setClient,
    failed: clientFailed,
    refresh: refreshClient,
  } = useSettingsData(api.getTailcatClientStatus);
  const [busyHost, setBusyHost] = useState(false);
  const [busyClient, setBusyClient] = useState(false);
  const [customMap, setDerpInput] = useState<string>();
  const derpInput = customMap ?? host?.derp_map_url ?? '';
  const [copying, setCopying] = useState(false);
  const [targetInput, setTargetInput] = useState('');
  const [message, setMessage] = useState('');
  const [errorMsg, setErrorMsg] = useState('');

  useEffect(() => {
    if (!host?.enabled && !client?.active) return;
    const timer = window.setInterval(() => {
      if (host?.enabled && !busyHost) void refreshHost();
      if (client?.active && !busyClient) void refreshClient();
    }, 5000);
    return () => window.clearInterval(timer);
  }, [host?.enabled, client?.active, busyHost, busyClient, refreshHost, refreshClient]);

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
        setErrorMsg(err instanceof Error ? err.message : t('settings.changeError'));
        return null;
      } finally {
        setBusyHost(false);
      }
    },
    [busyHost, t, setHost],
  );

  const handleCopy = async (text: string, label: string) => {
    try {
      setCopying(true);
      setMessage('');
      await navigator.clipboard.writeText(text);
      setErrorMsg('');
      setMessage(label);
    } catch {
      setErrorMsg(t('host.clipboardDenied'));
    } finally {
      setCopying(false);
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
      setErrorMsg(err instanceof Error ? err.message : t('settings.changeError'));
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
      setErrorMsg(err instanceof Error ? err.message : t('settings.changeError'));
    } finally {
      setBusyClient(false);
    }
  };

  if (!host)
    return (
      <SettingsGroup embedded={embedded} title={t('settings.tailcat')}>
        {hostFailed ? (
          <ActionError message={t('settings.loadError')} retry={refreshHost} />
        ) : (
          <p role="status">{t('common.loading')}</p>
        )}
      </SettingsGroup>
    );

  const targetCheck = validateTailcatAddress(targetInput);
  const requireApproval = host.require_approval ?? true;

  return (
    <SettingsGroup title={t('settings.tailcat')} embedded={embedded}>
      {hostFailed && <ActionError message={t('settings.loadError')} retry={refreshHost} />}
      <SettingRow title={t('settings.tailcatShare')} description={t('settings.tailcatHint')}>
        <Switch
          label={t('settings.tailcatShare')}
          checked={host.enabled}
          busy={busyHost}
          onChange={(enabled) =>
            applyHostUpdate({ enabled, derp_map_url: enabled ? derpInput.trim() : undefined })
          }
        />
      </SettingRow>
      <SettingRow
        title={t('settings.access')}
        description={t(requireApproval ? 'settings.askHint' : 'settings.autoHint')}
        stacked
      >
        <Segmented
          label={t('settings.access')}
          disabled={busyHost}
          value={requireApproval ? 'ask' : 'auto'}
          options={[
            { id: 'ask', label: t('settings.ask') },
            { id: 'auto', label: t('settings.ownDevices') },
          ]}
          onChange={(id) =>
            applyHostUpdate(
              id === 'ask'
                ? { require_approval: true }
                : { require_approval: false, persist_key: true },
            )
          }
        />
      </SettingRow>
      <SettingRow title={t('settings.persist')}>
        <Switch
          label={t('settings.persist')}
          disabled={busyHost}
          checked={Boolean(host.persist_key)}
          onChange={(persist_key) => applyHostUpdate({ persist_key })}
        />
      </SettingRow>
      <input
        type="text"
        value={derpInput}
        onChange={(event) => setDerpInput(event.target.value)}
        placeholder={t('host.tailcatDerpPlaceholder')}
        aria-label={t('host.tailcatDerpPlaceholder')}
        className={`${fieldClass} w-full tabular-nums`}
      />
      {host.enabled && (
        <>
          <div className="flex flex-wrap items-center gap-2">
            <span data-selectable className="mr-auto text-live-text">
              {t('host.tailcatActive')} {host.derp_region}
            </span>
            <Button
              disabled={busyHost}
              icon={<RefreshCw aria-hidden size={16} />}
              onClick={() => applyHostUpdate({ rotate_address: true }, t('host.tailcatRotated'))}
            >
              {t('host.tailcatRotate')}
            </Button>
          </div>
          {host.address && (
            <>
              <p data-selectable className="tabular-nums">
                {host.address}
              </p>
              <div className="flex flex-wrap gap-2">
                <Button
                  disabled={copying}
                  icon={<Copy aria-hidden size={16} />}
                  onClick={() => handleCopy(host.address ?? '', t('host.tailcatCopied'))}
                >
                  {t('host.tailcatCopyCode')}
                </Button>
                {host.cli_command && (
                  <Button
                    disabled={copying}
                    icon={<Copy aria-hidden size={16} />}
                    onClick={() => handleCopy(host.cli_command ?? '', t('host.tailcatCopied'))}
                  >
                    {t('host.tailcatCopyCommand')}
                  </Button>
                )}
              </div>
              <div data-selectable className="space-y-1 tabular-nums text-ink-2">
                <p>{t('host.tailcatPeersCount', { count: host.connected_peers })}</p>
                {host.peers?.map((p) => (
                  <p key={p.node_key}>
                    {p.path === 'direct' ? t('host.tailcatDirectPath') : t('host.tailcatRelayPath')}{' '}
                    · {p.path === 'direct' ? p.direct_addr || p.node_key : p.relay || p.node_key}
                  </p>
                ))}
              </div>
            </>
          )}
        </>
      )}
      <form
        className="flex flex-wrap items-center gap-2 border-t border-line pt-4"
        onSubmit={handleConnect}
      >
        <input
          type="text"
          value={targetInput}
          onChange={(e) => setTargetInput(e.target.value)}
          placeholder={t('host.tailcatConnectPlaceholder')}
          aria-label={t('host.tailcatConnectPlaceholder')}
          className={`${fieldClass} flex-[1_1_16rem] tabular-nums`}
        />
        <Button type="submit" disabled={busyClient || !targetCheck.valid}>
          {busyClient ? t('common.loading') : t('host.tailcatConnect')}
        </Button>
        {targetInput && !targetCheck.valid && (
          <p className="w-full text-warn-text">{t('host.tailcatInvalidAddress')}</p>
        )}
      </form>
      {clientFailed && <ActionError message={t('settings.loadError')} retry={refreshClient} />}
      {client?.active && client.local_url && (
        <div className="flex flex-wrap items-center gap-2">
          <p className="w-full tabular-nums" data-selectable>
            {client.local_url} ·{' '}
            {client.path === 'direct' ? t('host.tailcatDirectPath') : t('host.tailcatRelayPath')}
            {typeof client.latency_ms === 'number' &&
              client.latency_ms > 0 &&
              t('settings.latency', { ms: client.latency_ms })}
          </p>
          <a
            href={client.local_url}
            target="_blank"
            rel="noopener noreferrer"
            className={buttonClass({
              className:
                'max-w-full h-auto! min-h-10 whitespace-normal! py-2 pointer-coarse:min-h-11 motion-reduce:transition-none',
            })}
          >
            <ExternalLink size={16} aria-hidden />
            {t('host.tailcatOpenRemote')}
          </a>
          <Button
            variant="ghost"
            className="text-danger-text!"
            disabled={busyClient}
            icon={<Unplug size={16} aria-hidden />}
            onClick={handleDisconnect}
          >
            {t('host.tailcatDisconnect')}
          </Button>
        </div>
      )}
      {message && (
        <p role="status" className="text-live-text">
          {message}
        </p>
      )}
      {errorMsg && <ActionError message={t('settings.changeError')} detail={errorMsg} />}
    </SettingsGroup>
  );
}
