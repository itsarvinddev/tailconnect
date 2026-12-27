import { CircleAlert, CircleCheck, CircleMinus, RefreshCw, Settings } from 'lucide-react';
import { useState } from 'react';
import { MacControlLimit } from '../../components/capture/MacControlLimit';
import { Dialog } from '../../components/home/Dialog';
import type {
  SetupChecklistStep,
  SetupChecklistSummary,
} from '../../components/onboarding/setupChecklist';
import { ActionError } from '../../components/ui/ActionError';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
import { CopyAddress, openTailnetLink } from '../settings/HostConnection';
import type { HomeViewProps } from './HomeView';

type ComputerProps = Pick<
  HomeViewProps,
  'health' | 'tailnetStatus' | 'error' | 'onRefresh' | 'onNavigate'
> & {
  setup: SetupChecklistSummary;
  onSetPublic: (enabled: boolean) => Promise<void>;
  address: string;
  onClose: () => void;
};

function priority(step: SetupChecklistStep) {
  return step.optional ? 2 : step.done ? 1 : 0;
}

export function ThisComputer({
  setup,
  address,
  health,
  tailnetStatus: status,
  error,
  onRefresh,
  onClose,
  onNavigate,
  onSetPublic,
}: ComputerProps) {
  const { t } = useHostI18n();
  const [busy, setBusy] = useState('');
  const [problem, setProblem] = useState<unknown>();
  const limit = macControlLimit(health?.input_backend, health?.input_ready);
  const local = status?.mode === 'dev-local';
  const connected = status?.mode === 'tailnet' && status.ready;
  const name = health?.machine_name || status?.hostname || health?.hostname;
  const addresses = connected
    ? [...new Set([address, ...(status.tailnet_ips ?? [])].filter(Boolean))]
    : local && status.listen_addr
      ? [status.listen_addr]
      : [];
  const platform = {
    darwin: 'macOS',
    windows: 'Windows',
    linux: 'Linux',
    unknown: health?.host_os,
  };
  const names = {
    tailscale: t(local ? 'home.local' : 'home.tailscale'),
    screen: t('home.screen'),
    control: t('home.control'),
    funnel: t('home.public'),
  };
  const steps = setup.steps
    .filter((step) => step.id !== 'funnel' || connected)
    .sort((a, b) => priority(a) - priority(b));
  const actionLabel = (step: SetupChecklistStep) => {
    switch (step.action) {
      case 'tailscale_login':
        return t('home.signIn');
      case 'toggle_funnel':
        return t(step.done ? 'home.disable' : 'home.enable');
      case 'open_tailscale_dns':
        return t(step.externalUrl?.endsWith('/dns') ? 'home.dns' : 'home.acls');
      case 'open_screen_settings':
        return t('settings.screenRecording');
      case 'open_accessibility_settings':
        return t(setup.hostPlatform === 'darwin' ? 'settings.accessibility' : 'setup.allowControl');
      case 'none':
        return null;
    }
  };
  const description = (step: SetupChecklistStep) => {
    if (step.id === 'control' && limit) return <MacControlLimit limit={limit} />;
    if (step.id === 'funnel') {
      if (step.done) return status?.funnel_url || t('home.publicOn');
      if (step.action === 'open_tailscale_dns')
        return t(step.externalUrl?.endsWith('/dns') ? 'home.enableDns' : 'home.enableFunnel');
      return t('home.private');
    }
    if (step.id === 'tailscale') {
      if (!status) return t('home.unknown');
      if (local) return t('settings.local');
      if (!connected) return t('setup.whyTailscale');
      return (
        [status.self_login || status.self_display_name, status.tailnet_name]
          .filter(Boolean)
          .join(' · ') || t('session.connected')
      );
    }
    const linux = setup.hostPlatform === 'linux';
    if (step.done) return step.id === 'screen' && linux ? t('setup.portalNote') : t('host.ready');
    if (step.id === 'screen') {
      if (setup.hostPlatform === 'darwin') return t('home.screenHelp');
      if (linux) return health?.capture_hint || t('setup.whyScreenLinux');
      return t('home.captureHelp');
    }
    if (health?.input_backend?.endsWith('-control-unavailable') && health.input_hint)
      return health.input_hint;
    return t(setup.hostPlatform === 'windows' ? 'home.controlHelp' : 'setup.whyControl');
  };
  const run = async (step?: SetupChecklistStep) => {
    if (busy) return;
    setBusy(step?.id || 'refresh');
    setProblem(undefined);
    try {
      if (!step) {
        await onRefresh();
        return;
      }
      if (step.action === 'toggle_funnel') {
        await onSetPublic(!status?.funnel_active);
        return;
      }
      if (step.action === 'tailscale_login' || step.action === 'open_tailscale_dns') {
        await openTailnetLink(step.externalUrl);
      } else if (
        step.action === 'open_screen_settings' ||
        step.action === 'open_accessibility_settings'
      ) {
        const result = await api.openSystemSettings(
          step.action === 'open_screen_settings'
            ? 'screen_recording'
            : setup.hostPlatform === 'linux'
              ? 'input_access'
              : 'accessibility',
        );
        if (!result.opened) throw new Error(t('settings.openError'));
      }
      await onRefresh();
    } catch (err) {
      setProblem(err ?? true);
    } finally {
      setBusy('');
    }
  };

  return (
    <Dialog wide title={t('home.thisComputer')} onClose={onClose}>
      {!error && health?.status === 'ok' ? (
        <>
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="min-w-0 flex-1 basis-44">
              <p data-selectable className="text-base font-semibold">
                {name}
              </p>
              <p data-selectable className="text-ink-2 tabular-nums">
                {[platform[setup.hostPlatform], health.version].filter(Boolean).join(' · ')}
              </p>
            </div>
            <Button
              className="min-h-11 rounded-xl!"
              disabled={!!busy}
              icon={
                <RefreshCw
                  size={16}
                  aria-hidden
                  className={busy === 'refresh' ? 'motion-safe:animate-spin' : ''}
                />
              }
              onClick={() => void run()}
            >
              {t('host.refresh')}
            </Button>
          </div>
          <div>
            <div className="flex flex-wrap items-center justify-between gap-2 pb-3">
              <h3 className="text-[15px] font-semibold">{t('settings.remote')}</h3>
              <p
                role="status"
                className={status && setup.allRequiredReady ? 'text-live-text' : 'text-warn-text'}
              >
                {status
                  ? t('settings.progress', { done: setup.requiredDone, total: setup.requiredTotal })
                  : t('home.unknown')}
              </p>
            </div>
            <ul className="divide-y divide-line border-y border-line">
              {steps.map((step) => {
                const label = actionLabel(step);
                const done = step.id === 'tailscale' ? connected || local : step.done;
                const Icon = done ? CircleCheck : step.optional ? CircleMinus : CircleAlert;
                return (
                  <li key={step.id} className="flex flex-wrap items-center gap-x-3 gap-y-2 py-3">
                    <div className="flex min-w-0 flex-1 basis-56 items-start gap-2.5">
                      <Icon
                        aria-hidden
                        size={18}
                        className={`mt-0.5 shrink-0 ${done ? 'text-live-text' : step.optional ? 'text-ink-3' : 'text-warn-text'}`}
                      />
                      <div className="min-w-0">
                        <h4 className="font-semibold">
                          {names[step.id]}
                          {step.optional && (
                            <span className="ml-2 text-[13px] font-normal text-ink-2">
                              {t('settings.optional')}
                            </span>
                          )}
                        </h4>
                        <p data-selectable className="mt-0.5 text-ink-2">
                          {description(step)}
                        </p>
                      </div>
                    </div>
                    {label && (
                      <Button
                        className="h-auto! min-h-11 whitespace-normal! rounded-xl! py-2"
                        variant={step === steps[0] && !step.optional ? 'primary' : 'quiet'}
                        disabled={!!busy}
                        onClick={() => void run(step)}
                      >
                        {busy === step.id ? t('common.loading') : label}
                      </Button>
                    )}
                  </li>
                );
              })}
            </ul>
          </div>
          {addresses.length > 0 && (
            <div>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="font-semibold">{t('home.address')}</h3>
                {connected &&
                  typeof status.online_peer_count === 'number' &&
                  typeof status.peer_count === 'number' && (
                    <span className="tabular-nums text-ink-2">
                      {t('home.onlineCount', {
                        online: status.online_peer_count,
                        total: status.peer_count,
                      })}
                    </span>
                  )}
              </div>
              {addresses.map((value) => (
                <CopyAddress key={value} value={value} />
              ))}
            </div>
          )}
          <p className="flex flex-wrap items-center gap-2 text-ink-2">
            {t('shortcuts.panicCut')}
            <kbd className="rounded-lg bg-inset px-2 py-1 text-[13px] font-semibold">
              {t('home.panicKeys')}
            </kbd>
          </p>
        </>
      ) : error || health ? (
        <ActionError
          message={error || t('home.agentOffline')}
          retry={!busy ? () => void run() : undefined}
        />
      ) : (
        <p role="status" className="text-ink-2">
          {t('common.loading')}
        </p>
      )}
      {problem !== undefined && <ActionError message={t('home.tryAgain')} detail={problem} />}
      <Button
        icon={<Settings size={16} aria-hidden />}
        className="min-h-11 rounded-xl!"
        onClick={() => {
          onClose();
          onNavigate('settings');
        }}
      >
        {t('home.settings')}
      </Button>
    </Dialog>
  );
}
