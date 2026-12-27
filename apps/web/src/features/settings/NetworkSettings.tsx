import type { TailnetStatusResponse } from '@tailconnect/protocol';
import { CircleCheck, Network, RefreshCw, Unplug } from 'lucide-react';
import { useState } from 'react';
import { DirectNetworkSection } from '../../components/network/DirectNetworkSection';
import { TailcatSection } from '../../components/network/TailcatSection';
import { DeviceInvitesPanel } from '../../components/tailnet/DeviceInvitesPanel';
import { ActionError } from '../../components/ui/ActionError';
import { Button } from '../../components/ui/Button';
import { SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { Switch } from '../../components/ui/Switch';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { CopyAddress, openTailnetLink } from './HostConnection';

interface NetworkProps {
  tailnetStatus: TailnetStatusResponse | null;
  onRefreshHost?: () => Promise<void>;
}

export function NetworkSettings({ active, ...props }: NetworkProps & { active: boolean }) {
  if (!active) return null;
  return (
    <>
      <TailnetOverview {...props} />
      <DirectNetworkSection />
      <TailcatSection />
      <DeviceInvitesPanel />
    </>
  );
}

export function TailnetOverview({ tailnetStatus: status, onRefreshHost }: NetworkProps) {
  const { t } = useHostI18n();
  const [busy, setBusy] = useState<'login' | 'funnel' | 'refresh'>();
  const [error, setError] = useState<unknown>();

  async function run(action: 'login' | 'funnel' | 'refresh') {
    if (busy) return;
    setBusy(action);
    setError(undefined);
    try {
      if (action === 'login') await openTailnetLink(status?.auth_url);
      if (action === 'funnel' && status) {
        await api.setTailnetFunnel({ enabled: !status.funnel_active });
      }
      await onRefreshHost?.();
    } catch (err) {
      setError(err ?? true);
    } finally {
      setBusy(undefined);
    }
  }

  const local = status?.mode === 'dev-local';
  const connected = status?.mode === 'tailnet' && status.ready;
  const Icon = local ? Network : connected ? CircleCheck : Unplug;
  const name = status?.magic_dns_name || status?.hostname;
  const capabilities = status?.capabilities;
  const account = [
    ...new Set([status?.self_display_name, status?.self_login].filter(Boolean)),
  ].join(' · ');
  return (
    <SettingsGroup
      title={t('settings.tailscale')}
      action={
        status && (
          <span
            role="status"
            className={`inline-flex items-center gap-1.5 font-medium ${local ? 'text-ink-2' : connected ? 'text-live-text' : 'text-warn-text'}`}
          >
            <Icon aria-hidden size={17} />
            {t(local ? 'settings.local' : connected ? 'session.connected' : 'home.offline')}
          </span>
        )
      }
    >
      {!status ? (
        <ActionError
          message={t('settings.loadError')}
          retry={onRefreshHost && !busy ? () => void run('refresh') : undefined}
        />
      ) : local ? (
        <SettingRow title={t('home.local')} description={t('home.localEmpty')}>
          {status.listen_addr && <CopyAddress value={status.listen_addr} />}
        </SettingRow>
      ) : (
        <>
          {!connected && (
            <div className="flex flex-wrap items-center gap-2">
              <Button disabled={!!busy} variant="primary" onClick={() => void run('login')}>
                {t(busy === 'login' ? 'common.loading' : 'home.signIn')}
              </Button>
              {onRefreshHost && (
                <Button
                  variant="ghost"
                  icon={<RefreshCw size={16} aria-hidden />}
                  disabled={!!busy}
                  onClick={() => void run('refresh')}
                >
                  {t('host.refresh')}
                </Button>
              )}
            </div>
          )}
          {(account || status.tailnet_name) && (
            <SettingRow
              title={t('settings.login')}
              description={<span data-selectable>{account || t('settings.unknown')}</span>}
            >
              {status.tailnet_name && (
                <span data-selectable className="text-ink-2">
                  {status.tailnet_name}
                </span>
              )}
            </SettingRow>
          )}
          {connected && (
            <>
              <SettingRow
                title={t('settings.hostname')}
                description={t('settings.dns', {
                  dns: t(capabilities?.magic_dns_enabled ? 'common.on' : 'common.off'),
                  https: t(capabilities?.https_enabled ? 'common.on' : 'common.off'),
                })}
              >
                {name ? <CopyAddress value={name} /> : t('settings.unknown')}
              </SettingRow>
              <SettingRow title={t('settings.ips')}>
                {status.tailnet_ips?.length
                  ? status.tailnet_ips.map((ip) => <CopyAddress key={ip} value={ip} />)
                  : t('settings.unknown')}
              </SettingRow>
              <SettingRow
                title={t('settings.funnel')}
                description={t(
                  capabilities?.funnel_capable || status.funnel_active
                    ? 'settings.guestHint'
                    : 'settings.funnelMissing',
                )}
              >
                <Switch
                  label={t('settings.funnel')}
                  checked={status.funnel_active}
                  busy={busy === 'funnel'}
                  disabled={!status.funnel_active && !capabilities?.funnel_capable}
                  onChange={() => void run('funnel')}
                />
              </SettingRow>
              <SettingRow title={t('settings.proxy')} description={t('settings.proxyHint')}>
                {status.loopback_proxy_addr ? (
                  <CopyAddress value={status.loopback_proxy_addr} />
                ) : (
                  t('common.off')
                )}
              </SettingRow>
            </>
          )}
        </>
      )}
      {error !== undefined && <ActionError message={t('home.tryAgain')} detail={error} />}
    </SettingsGroup>
  );
}
