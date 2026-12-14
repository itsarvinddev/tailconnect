import type { TailnetStatusResponse } from '@tailassist/protocol';
import { useState } from 'react';
import { DirectNetworkSection } from '../../components/network/DirectNetworkSection';
import { TailcatSection } from '../../components/network/TailcatSection';
import { DeviceInvitesPanel } from '../../components/tailnet/DeviceInvitesPanel';
import { ActionError } from '../../components/ui/ActionError';
import { SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { Switch } from '../../components/ui/Switch';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

export function NetworkSettings({
  active,
  tailnetStatus,
  onRefreshHost,
}: {
  active: boolean;
  tailnetStatus: TailnetStatusResponse | null;
  onRefreshHost?: () => Promise<void>;
}) {
  const { t } = useHostI18n();
  const [funnelBusy, setFunnelBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  const handleToggleFunnel = async () => {
    if (!tailnetStatus || funnelBusy) return;
    setFunnelBusy(true);
    setError(undefined);
    try {
      await api.setTailnetFunnel({ enabled: !tailnetStatus.funnel_active });
      await onRefreshHost?.();
    } catch (err) {
      setError(err ?? true);
    } finally {
      setFunnelBusy(false);
    }
  };
  if (!active) return null;
  const capabilities = tailnetStatus?.capabilities;
  return (
    <>
      <SettingsGroup title={t('settings.tailscale')}>
        {tailnetStatus ? (
          <>
            <SettingRow
              title={t('settings.hostname')}
              description={
                <span data-selectable className="tabular-nums">
                  {tailnetStatus.magic_dns_name || tailnetStatus.hostname || t('settings.unknown')}
                </span>
              }
            >
              <span className="text-ink-2">
                {t('settings.dns', {
                  dns: t(capabilities?.magic_dns_enabled ? 'common.on' : 'common.off'),
                  https: t(capabilities?.https_enabled ? 'common.on' : 'common.off'),
                })}
              </span>
            </SettingRow>
            <SettingRow
              title={t('settings.funnel')}
              description={t(
                capabilities?.funnel_capable ? 'settings.guestHint' : 'settings.funnelMissing',
              )}
            >
              {tailnetStatus.mode === 'tailnet' && tailnetStatus.ready ? (
                <Switch
                  label={t('settings.funnel')}
                  checked={tailnetStatus.funnel_active}
                  busy={funnelBusy}
                  disabled={!tailnetStatus.funnel_active && !capabilities?.funnel_capable}
                  onChange={handleToggleFunnel}
                />
              ) : (
                <span className="text-ink-2">{t('settings.local')}</span>
              )}
            </SettingRow>
            {error !== undefined && (
              <ActionError message={t('settings.changeError')} detail={error} />
            )}
            <SettingRow title={t('settings.ips')}>
              <span data-selectable className="tabular-nums text-ink-2">
                {tailnetStatus.tailnet_ips?.join(', ') || tailnetStatus.mode}
              </span>
            </SettingRow>
            <SettingRow title={t('settings.proxy')} description={t('settings.proxyHint')}>
              <span data-selectable className="tabular-nums text-ink-2">
                {tailnetStatus.loopback_proxy_addr || t('common.off')}
              </span>
            </SettingRow>
          </>
        ) : (
          <ActionError message={t('settings.loadError')} />
        )}
      </SettingsGroup>
      <DirectNetworkSection />
      <TailcatSection />
      <DeviceInvitesPanel />
    </>
  );
}
