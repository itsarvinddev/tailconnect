import type {
  HealthResponse,
  ReadinessCheck,
  SystemReadinessResponse,
  TailnetStatusResponse,
} from '@tailconnect/protocol';
import { ChevronDown, CircleAlert, CircleCheck, CircleMinus, RefreshCw } from 'lucide-react';
import { useState } from 'react';
import { MacControlLimit } from '../../components/capture/MacControlLimit';
import { detectHostPlatform } from '../../components/onboarding/setupChecklist';
import { ActionError } from '../../components/ui/ActionError';
import { Button } from '../../components/ui/Button';
import { SettingsGroup } from '../../components/ui/SettingRow';
import { api } from '../../lib/api';
import { isMacControlRestricted, macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
import { openTailnetLink } from './HostConnection';

interface ReadinessProps {
  health: HealthResponse | null;
  status: TailnetStatusResponse | null;
  readiness?: SystemReadinessResponse;
  refresh: () => void;
  loading: boolean;
  error: unknown;
  onNetwork: () => void;
}

function priority(check: ReadinessCheck) {
  return check.ready ? 2 : check.required ? 0 : 1;
}

export function ReadinessPanel({
  health,
  status,
  readiness,
  refresh,
  loading,
  error,
  onNetwork,
}: ReadinessProps) {
  const { t } = useHostI18n();
  const [opening, setOpening] = useState('');
  const [failed, setFailed] = useState<{ id: string; reason: unknown }>();
  const host = health?.machine_name || status?.hostname || health?.hostname;
  const platform = detectHostPlatform(readiness?.host_os || health?.host_os);
  const local = (status?.mode || health?.mode) === 'dev-local';
  const titles: Record<string, string> = {
    screen_capture: t('home.screen'),
    remote_hid: t('home.control'),
    remote_input: t('home.control'),
    desktop_audio: t('call.audio'),
    clipboard_sync: t('call.clipboard'),
    tailnet_transport: t(local ? 'home.local' : 'settings.tailscale'),
  };
  const checks = (readiness?.checks ?? []).map((check) => {
    const input = check.id === 'remote_hid' || check.id === 'remote_input';
    const limit = input ? macControlLimit(check.detail, check.ready) : undefined;
    return { ...check, input, limit, ready: check.ready && !isMacControlRestricted(limit) };
  });
  checks.sort((a, b) => priority(a) - priority(b));
  const blocked = checks.some((check) => check.required && !check.ready);

  const why = (check: ReadinessCheck, input: boolean) => {
    if (input) return t(platform === 'windows' ? 'home.controlHelp' : 'setup.whyControl');
    switch (check.id) {
      case 'screen_capture':
        if (platform === 'darwin') return t('home.screenHelp');
        if (platform === 'linux') return check.guidance || t('setup.whyScreenLinux');
        return t('home.captureHelp');
      case 'tailnet_transport':
        return t('setup.whyTailscale');
      case 'desktop_audio':
        return t('setup.whyAudio');
      case 'clipboard_sync':
        return t('setup.whyClipboard');
      default:
        return check.guidance || check.detail;
    }
  };

  async function signIn(id: string) {
    setOpening(id);
    setFailed(undefined);
    try {
      await openTailnetLink(status?.auth_url);
    } catch (reason) {
      setFailed({ id, reason });
    } finally {
      setOpening('');
    }
  }

  async function openSettings(
    id: string,
    pane: 'accessibility' | 'screen_recording' | 'input_access',
  ) {
    setOpening(id);
    setFailed(undefined);
    try {
      const result = await api.openSystemSettings(pane);
      if (!result.opened) setFailed({ id, reason: null });
      else if (pane === 'input_access') refresh();
    } catch (reason) {
      setFailed({ id, reason });
    } finally {
      setOpening('');
    }
  }

  return (
    <SettingsGroup
      title={host || t('settings.computer')}
      action={
        <Button
          disabled={loading}
          onClick={refresh}
          icon={
            <RefreshCw
              size={16}
              aria-hidden
              className={loading ? 'motion-safe:animate-spin' : ''}
            />
          }
        >
          {t('host.refresh')}
        </Button>
      }
    >
      {error != null ? (
        <ActionError message={t('settings.loadError')} detail={error} retry={refresh} />
      ) : loading && !readiness ? (
        <p role="status" className="text-ink-2">
          {t('common.loading')}
        </p>
      ) : !checks.length ? (
        <p className="text-ink-2">{t('settings.noChecks')}</p>
      ) : (
        <>
          <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
            <h3 className="text-[15px] font-semibold">{t('settings.checks')}</h3>
            <p role="status" className={blocked ? 'text-warn-text' : 'text-live-text'}>
              {t(blocked ? 'settings.needsAction' : 'settings.allReady')}
            </p>
          </div>
          <ul className="divide-y divide-line border-t border-line">
            {checks.map((check) => {
              const { id, required, limit, ready, input } = check;
              const title = titles[id] || check.title;
              const screen = id === 'screen_capture';
              const transport = id === 'tailnet_transport';
              const canOpen =
                !limit &&
                ((input && (platform === 'darwin' || platform === 'linux')) ||
                  (screen && platform === 'darwin'));
              const detail = check.detail || check.guidance;
              if (ready) {
                return (
                  <li key={id}>
                    <details className="group">
                      <summary className="flex min-h-12 cursor-pointer list-none flex-wrap items-center gap-2 py-3 [&::-webkit-details-marker]:hidden">
                        <CircleCheck aria-hidden size={18} className="shrink-0 text-live-text" />
                        <span className="min-w-0 flex-1 font-medium">{title}</span>
                        <span className="text-[13px] text-live-text">
                          {limit ? <MacControlLimit limit={limit} /> : t('settings.ready')}
                        </span>
                        <ChevronDown
                          aria-hidden
                          size={16}
                          className="shrink-0 text-ink-2 group-open:rotate-180 motion-safe:transition-transform"
                        />
                      </summary>
                      <p data-selectable className="pb-3 pl-6 text-[13px] text-ink-2">
                        {detail || t('settings.unknown')}
                      </p>
                      {id === 'screen_capture' && platform === 'linux' && (
                        <p className="pb-3 pl-6 text-[13px] text-ink-2">{t('setup.portalNote')}</p>
                      )}
                    </details>
                  </li>
                );
              }
              const technical = check.guidance;
              return (
                <li key={id} className="space-y-2 py-4 last:pb-0">
                  <div className="flex flex-wrap items-center gap-2">
                    {required ? (
                      <CircleAlert aria-hidden size={18} className="shrink-0 text-warn-text" />
                    ) : (
                      <CircleMinus aria-hidden size={18} className="shrink-0 text-ink-3" />
                    )}
                    <span className="min-w-0 flex-1 font-semibold">{title}</span>
                    <span
                      className={`text-[13px] font-medium ${required ? 'text-warn-text' : 'text-ink-2'}`}
                    >
                      {t(required ? 'settings.needsAction' : 'settings.optional')}
                    </span>
                  </div>
                  <div className="space-y-3 pl-6">
                    <p data-selectable className="leading-relaxed text-ink-2">
                      {limit ? (
                        <MacControlLimit limit={limit} />
                      ) : (
                        why(check, input) || t('settings.unknown')
                      )}
                    </p>
                    {transport && !local && (
                      <div className="flex flex-wrap gap-3">
                        <Button
                          variant="primary"
                          disabled={!!opening}
                          onClick={() => void signIn(id)}
                        >
                          {t(opening === id ? 'common.loading' : 'home.signIn')}
                        </Button>
                        <Button onClick={onNetwork}>{t('settings.network')}</Button>
                      </div>
                    )}
                    {canOpen && (
                      <Button
                        variant={required ? 'primary' : 'quiet'}
                        onClick={() =>
                          void openSettings(
                            id,
                            !input
                              ? 'screen_recording'
                              : platform === 'linux'
                                ? 'input_access'
                                : 'accessibility',
                          )
                        }
                        disabled={!!opening}
                      >
                        {t(
                          opening === id
                            ? 'common.loading'
                            : screen
                              ? 'settings.screenRecording'
                              : platform === 'darwin'
                                ? 'settings.accessibility'
                                : 'setup.allowControl',
                        )}
                      </Button>
                    )}
                    {failed?.id === id && (
                      <ActionError
                        message={t(
                          transport || platform === 'linux' ? 'error.failed' : 'settings.openError',
                        )}
                        detail={failed.reason}
                      />
                    )}
                    {technical && !limit && (
                      <details className="text-[13px] text-ink-2">
                        <summary className="cursor-pointer">{t('setup.details')}</summary>
                        <p data-selectable className="mt-1">
                          {technical}
                        </p>
                      </details>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        </>
      )}
    </SettingsGroup>
  );
}
