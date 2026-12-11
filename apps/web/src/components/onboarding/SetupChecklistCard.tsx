import type { HealthResponse, TailnetStatusResponse } from '@tailassist/protocol';
import {
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Circle,
  ExternalLink,
  Globe,
  LogIn,
  ShieldCheck,
  Sparkles,
  X,
} from 'lucide-react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../../lib/api';
import {
  computeSetupChecklist,
  openExternalWithFallback,
  type SetupChecklistStep,
} from './setupChecklist';

const DISMISS_STORAGE_KEY = 'tailassist.setup_checklist_dismissed.v1';

interface SetupChecklistCardProps {
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  onRefresh: () => Promise<void>;
  onError: (msg: string) => void;
}

export function SetupChecklistCard({
  health,
  tailnetStatus,
  onRefresh,
  onError,
}: SetupChecklistCardProps) {
  const [busyStep, setBusyStep] = useState<string | null>(null);
  const [expandedWhenReady, setExpandedWhenReady] = useState(false);
  const [dismissed, setDismissed] = useState<boolean>(() => {
    try {
      return window.localStorage.getItem(DISMISS_STORAGE_KEY) === '1';
    } catch {
      return false;
    }
  });

  const timersRef = useRef<number[]>([]);
  useEffect(() => {
    return () => {
      for (const id of timersRef.current) {
        window.clearTimeout(id);
      }
      timersRef.current = [];
    };
  }, []);

  const summary = useMemo(
    () => computeSetupChecklist(health, tailnetStatus),
    [health, tailnetStatus],
  );

  if (health?.status !== 'ok') {
    return null;
  }

  // Once all required steps are green and the user dismissed the checklist, stay out of the way.
  if (summary.allRequiredReady && dismissed && !expandedWhenReady) {
    return null;
  }

  const handleDismiss = () => {
    setDismissed(true);
    setExpandedWhenReady(false);
    try {
      window.localStorage.setItem(DISMISS_STORAGE_KEY, '1');
    } catch {
      // ignore storage restrictions
    }
  };

  const scheduleRefresh = () => {
    const id = window.setTimeout(() => {
      timersRef.current = timersRef.current.filter((t) => t !== id);
      void onRefresh();
    }, 1800);
    timersRef.current.push(id);
  };

  const openInDefaultBrowser = async (url: string) => {
    await openExternalWithFallback(url, {
      hostname: window.location.hostname,
      openViaHost: (target) => api.openExternalURL(target),
      openWindow: (target) => {
        window.open(target, '_blank', 'noopener,noreferrer');
      },
    });
  };

  const handleStepAction = async (step: SetupChecklistStep) => {
    if (busyStep) return;
    setBusyStep(step.id);
    try {
      switch (step.action) {
        case 'tailscale_login': {
          let authUrl = step.externalUrl;
          if (!authUrl) {
            const res = await api.startTailnetLogin();
            authUrl = res.auth_url || undefined;
          }
          if (authUrl) {
            await openInDefaultBrowser(authUrl);
          }
          scheduleRefresh();
          break;
        }
        case 'open_screen_settings':
          await api.openSystemSettings('screen_recording');
          scheduleRefresh();
          break;
        case 'open_accessibility_settings':
          await api.openSystemSettings('accessibility');
          scheduleRefresh();
          break;
        case 'toggle_funnel':
          await api.setTailnetFunnel({ enabled: !tailnetStatus?.funnel_active });
          await onRefresh();
          break;
        case 'open_tailscale_dns':
          if (step.externalUrl) {
            await openInDefaultBrowser(step.externalUrl);
          }
          break;
        default:
          break;
      }
    } catch (err) {
      onError(err instanceof Error ? err.message : 'Unable to complete setup action.');
    } finally {
      setBusyStep(null);
    }
  };

  // Compact green summary bar when all required steps are complete.
  if (summary.allRequiredReady && !expandedWhenReady) {
    return (
      <section className="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-live-soft/30 px-6 py-2">
        <div className="flex items-center gap-2 text-xs text-live-text">
          <ShieldCheck className="h-3.5 w-3.5 shrink-0" />
          <span className="font-medium">
            Setup complete ({summary.requiredDone}/{summary.requiredTotal}) — ready for remote
            control &amp; screen sharing
          </span>
        </div>
        <div className="flex items-center gap-1.5">
          <button
            type="button"
            onClick={() => setExpandedWhenReady(true)}
            className="inline-flex h-6 items-center gap-1 rounded px-2 text-[11px] font-medium text-ink-2 transition hover:bg-surface hover:text-ink"
          >
            Setup Guide
            <ChevronDown className="h-3 w-3" />
          </button>
          <button
            type="button"
            onClick={handleDismiss}
            title="Dismiss setup banner"
            className="inline-flex h-6 w-6 items-center justify-center rounded text-ink-3 transition hover:bg-surface hover:text-ink"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      </section>
    );
  }

  return (
    <section className="border-b border-line bg-rail/70 px-6 py-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Sparkles className="h-4 w-4 text-accent-text" />
          <h2 className="text-xs font-semibold text-ink">Quick Setup Checklist</h2>
          <span
            className={`rounded-full border px-2 py-0.5 font-mono text-[10.5px] ${
              summary.allRequiredReady
                ? 'border-live/30 bg-live-soft text-live-text'
                : 'border-warn/30 bg-warn-soft text-warn-text'
            }`}
          >
            {summary.requiredDone}/{summary.requiredTotal} ready
          </span>
        </div>
        {summary.allRequiredReady && (
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => setExpandedWhenReady(false)}
              className="inline-flex h-6 items-center gap-1 rounded px-2 text-[11px] font-medium text-ink-2 transition hover:bg-surface hover:text-ink"
            >
              Collapse
              <ChevronUp className="h-3 w-3" />
            </button>
            <button
              type="button"
              onClick={handleDismiss}
              title="Dismiss setup checklist"
              className="inline-flex h-6 w-6 items-center justify-center rounded text-ink-3 transition hover:bg-surface hover:text-ink"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}
      </div>

      <div className="mt-3 grid gap-2 sm:grid-cols-2 lg:grid-cols-4">
        {summary.steps.map((step) => {
          const isBusy = busyStep === step.id;
          return (
            <div
              key={step.id}
              className={`flex flex-col justify-between rounded-lg border p-3 transition ${
                step.done
                  ? 'border-live/25 bg-live-soft/15'
                  : step.optional
                    ? 'border-line bg-inset/70'
                    : 'border-warn/30 bg-inset'
              }`}
            >
              <div>
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-1.5 min-w-0">
                    {step.done ? (
                      <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-live-text" />
                    ) : (
                      <Circle
                        className={`h-3.5 w-3.5 shrink-0 ${
                          step.optional ? 'text-ink-3' : 'text-warn-text'
                        }`}
                      />
                    )}
                    <span className="truncate text-xs font-semibold text-ink">{step.title}</span>
                  </div>
                  {step.optional && !step.done && (
                    <span className="shrink-0 rounded bg-surface px-1.5 py-0.5 text-[9.5px] font-medium uppercase tracking-wide text-ink-3">
                      Optional
                    </span>
                  )}
                </div>
                <p className="mt-1.5 text-[11px] leading-relaxed text-ink-2">{step.description}</p>
              </div>

              {step.action !== 'none' && step.actionLabel && (
                <div className="mt-2.5">
                  <button
                    type="button"
                    disabled={isBusy}
                    onClick={() => void handleStepAction(step)}
                    className={`inline-flex h-7 w-full items-center justify-center gap-1.5 rounded-md px-2.5 text-[11px] font-semibold transition disabled:opacity-60 ${
                      step.done
                        ? 'border border-line-strong bg-surface text-ink-2 hover:bg-surface-hover hover:text-ink'
                        : step.optional
                          ? 'border border-line-strong bg-surface text-ink hover:bg-surface-hover'
                          : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
                    }`}
                  >
                    {step.action === 'tailscale_login' ? (
                      <LogIn className="h-3 w-3" />
                    ) : step.action === 'toggle_funnel' ? (
                      <Globe className="h-3 w-3" />
                    ) : (
                      <ExternalLink className="h-3 w-3" />
                    )}
                    {isBusy ? 'Working…' : step.actionLabel}
                  </button>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </section>
  );
}
