import { Circle, CircleCheck } from 'lucide-react';
import { useState } from 'react';
import { MacControlLimit } from '../../components/capture/MacControlLimit';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import {
  openExternalWithFallback,
  type SetupChecklistStep,
  type SetupChecklistSummary,
} from '../../components/onboarding/setupChecklist';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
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
  const [problem, setProblem] = useState('');
  const limit = macControlLimit(health?.input_backend, health?.input_ready);
  const local = status?.mode === 'dev-local';
  const names = {
    tailscale: t(local ? 'home.local' : 'home.tailscale'),
    screen: t('home.screen'),
    control: t('home.control'),
    funnel: t('home.public'),
  };
  const actionLabel = (step: SetupChecklistStep) => {
    switch (step.action) {
      case 'tailscale_login':
        return t('home.signIn');
      case 'toggle_funnel':
        return t(step.done ? 'home.disable' : 'home.enable');
      case 'open_tailscale_dns':
        return t(step.externalUrl?.endsWith('/dns') ? 'home.dns' : 'home.acls');
      case 'open_screen_settings':
      case 'open_accessibility_settings':
        return t('host.openSettings');
      case 'none':
        return step.id === 'control' && !step.done && !limit ? t('host.openSettings') : null;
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
    if (step.done) return t('host.ready');
    if (step.id === 'screen')
      return (
        health?.capture_hint ||
        t(setup.hostPlatform === 'darwin' ? 'home.screenHelp' : 'home.captureHelp')
      );
    if (step.id === 'control') return health?.input_hint || t('home.controlHelp');
    return t('home.setup');
  };
  const run = async (step: SetupChecklistStep) => {
    setBusy(step.id);
    setProblem('');
    try {
      if (step.action === 'toggle_funnel') {
        await onSetPublic(!status?.funnel_active);
        return;
      }
      if (step.action === 'tailscale_login' || step.action === 'open_tailscale_dns') {
        const url = step.externalUrl || (await api.startTailnetLogin()).auth_url;
        if (url)
          await openExternalWithFallback(url, {
            hostname: window.location.hostname,
            openViaHost: api.openExternalURL,
            openWindow: (target) => window.open(target, '_blank', 'noopener,noreferrer'),
          });
      } else {
        await api.openSystemSettings(
          step.action === 'open_screen_settings' ? 'screen_recording' : 'accessibility',
        );
      }
      window.setTimeout(() => void onRefresh(), 1800);
    } catch (err) {
      setProblem(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setBusy('');
    }
  };
  return (
    <Dialog wide title={t('home.thisComputer')} onClose={onClose}>
      {health?.status === 'ok' && (
        <>
          <div>
            <div className="flex flex-wrap items-center gap-2">
              <p data-selectable className="min-w-0 flex-1 break-all font-semibold tabular-nums">
                {address}
              </p>
              <CopyButton value={address} />
            </div>
            <p data-selectable className="text-ink-2 tabular-nums">
              {[health.host_os, health.version, ...(status?.tailnet_ips ?? [])]
                .filter(Boolean)
                .join(' · ')}
            </p>
            {status?.mode === 'tailnet' &&
              typeof status.peer_count === 'number' &&
              typeof status.online_peer_count === 'number' && (
                <p className="mt-1 text-ink-2 tabular-nums">
                  {t('home.onlineCount', {
                    online: status.online_peer_count,
                    total: status.peer_count,
                  })}
                </p>
              )}
          </div>
          {setup.steps.map((step) => {
            const label = actionLabel(step);
            if (step.id === 'funnel' && (local || !status?.ready)) return null;
            return (
              <div key={step.id} className="flex flex-wrap items-center gap-3">
                {step.done ? (
                  <CircleCheck size={18} className="text-live-text" />
                ) : (
                  <Circle size={18} className={step.optional ? 'text-ink-3' : 'text-warn-text'} />
                )}
                <div className="min-w-0 flex-1 basis-48">
                  <h3 className="font-semibold">{names[step.id]}</h3>
                  <p data-selectable className="text-ink-2">
                    {description(step)}
                  </p>
                </div>
                {label && (
                  <Button
                    className="h-auto! min-h-10 whitespace-normal! py-2"
                    disabled={!!busy}
                    onClick={() => void run(step)}
                  >
                    {busy === step.id ? t('common.loading') : label}
                  </Button>
                )}
              </div>
            );
          })}
          <p className="text-ink-2">
            {t('shortcuts.panicCut')} · <kbd>{t('home.panicKeys')}</kbd>
          </p>
        </>
      )}
      {(problem || error) && (
        <p role="alert" data-selectable className="text-danger-text">
          {problem || error}
        </p>
      )}
      <Button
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
