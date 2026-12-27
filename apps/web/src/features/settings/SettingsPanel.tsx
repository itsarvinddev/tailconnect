import type { AuditLogEntry, HealthResponse, TailnetStatusResponse } from '@tailconnect/protocol';
import {
  ChevronDown,
  Download,
  Image,
  Monitor,
  MousePointer2,
  Network,
  Palette,
  Users,
} from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { DisplayManagerPanel } from '../../components/capture/DisplayManagerPanel';
import { HostServicesPanel } from '../../components/capture/HostServicesPanel';
import { useSettingsData } from '../../components/ui/useSettingsData';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { Appearance } from './Appearance';
import { CapturePanel } from './CapturePanel';
import { NetworkSettings } from './NetworkSettings';
import { PeopleAndPrivacy } from './PeopleAndPrivacy';
import { ReadinessPanel } from './ReadinessPanel';
import { RemoteSettings } from './RemoteSettings';
import { Updates } from './Updates';

interface SettingsPanelProps {
  health: HealthResponse | null;
  tailnetStatus?: TailnetStatusResponse | null;
  auditLogs?: AuditLogEntry[];
  onRefreshHost?: () => Promise<void>;
}

const sections = [
  ['computer', Monitor],
  ['remote', MousePointer2],
  ['quality', Image],
  ['network', Network],
  ['privacy', Users],
  ['appearance', Palette],
  ['updates', Download],
] as const;
type Section = (typeof sections)[number][0];

async function readSystem() {
  const [readiness, capture] = await Promise.all([
    api.getSystemReadiness(),
    api.getCaptureStatus().catch(() => null),
  ]);
  return { readiness, capture };
}

export function SettingsPanel({
  health,
  tailnetStatus = null,
  auditLogs = [],
  onRefreshHost,
}: SettingsPanelProps) {
  const { t } = useHostI18n();
  const [active, setActive] = useState<Section>('computer');
  const top = useRef<HTMLDivElement>(null);
  const { value, refresh, poll, loading, error } = useSettingsData(readSystem);
  const unfinished = value?.readiness?.checks?.some((check) => !check.ready) ?? false;

  useEffect(() => {
    if (active !== 'computer') return;
    const recheck = () => {
      if (document.visibilityState !== 'hidden') void poll();
    };
    window.addEventListener('focus', recheck);
    const timer = unfinished ? window.setInterval(recheck, 3000) : undefined;
    return () => {
      window.removeEventListener('focus', recheck);
      window.clearInterval(timer);
    };
  }, [active, poll, unfinished]);

  function selectSection(section: Section) {
    if (section === 'computer' && active !== section) void refresh();
    setActive(section);
    top.current?.scrollIntoView({ block: 'start' });
  }

  return (
    <div
      ref={top}
      className="mx-auto w-full max-w-[1240px] shrink-0 px-4 py-4 text-ink [overflow-wrap:anywhere] md:px-6 md:py-7 xl:px-8"
    >
      <h1 className="mb-6 hidden font-display text-[32px] font-bold leading-tight md:block xl:text-[36px]">
        {t('settings.title')}
      </h1>
      <div className="grid min-w-0 grid-cols-1 items-start gap-4 lg:grid-cols-[11rem_minmax(0,1fr)] lg:gap-5 xl:grid-cols-[13rem_minmax(0,1fr)] xl:gap-7">
        <div className="relative lg:hidden">
          <select
            aria-label={t('settings.title')}
            value={active}
            onChange={(event) => selectSection(event.target.value as Section)}
            className="h-12 w-full min-w-0 appearance-none rounded-xl border border-line-strong bg-surface px-4 pr-11 text-base font-semibold"
          >
            {sections.map(([id]) => (
              <option key={id} value={id}>
                {t(`settings.${id}`)}
              </option>
            ))}
          </select>
          <ChevronDown
            aria-hidden
            size={18}
            className="pointer-events-none absolute right-4 top-4"
          />
        </div>
        <nav
          aria-label={t('settings.title')}
          className="hidden min-w-0 gap-1 lg:sticky lg:top-5 lg:flex lg:flex-col"
        >
          {sections.map(([id, Icon]) => (
            <button
              key={id}
              type="button"
              aria-current={active === id ? 'page' : undefined}
              className={`flex min-h-11 items-center gap-3 rounded-xl px-3 py-2 text-left text-sm font-semibold motion-safe:transition-colors ${active === id ? 'bg-accent-soft text-accent-text' : 'text-ink-2 hover:bg-surface-hover hover:text-ink'}`}
              onClick={() => selectSection(id)}
            >
              <Icon size={18} className="shrink-0" aria-hidden />
              {t(`settings.${id}`)}
            </button>
          ))}
        </nav>
        <div className="min-w-0 space-y-4 [&>.rounded-card]:rounded-2xl [&>.rounded-card]:border [&>.rounded-card]:border-line [&>.rounded-card]:shadow-none [&_h2]:text-xl [&_button:not([role=switch],[aria-pressed])]:rounded-xl pointer-coarse:[&_button.w-10]:min-w-11">
          {active === 'appearance' && <Appearance />}
          {active === 'computer' && (
            <>
              <ReadinessPanel
                health={health}
                status={tailnetStatus}
                readiness={value?.readiness}
                refresh={refresh}
                loading={loading}
                error={error}
                onNetwork={() => selectSection('network')}
              />
              <CapturePanel>
                <DisplayManagerPanel />
              </CapturePanel>
              <CapturePanel>
                <HostServicesPanel />
              </CapturePanel>
            </>
          )}
          <RemoteSettings
            active={active}
            readiness={value?.readiness ?? null}
            captureStatus={value?.capture ?? null}
          />
          <NetworkSettings
            active={active === 'network'}
            tailnetStatus={tailnetStatus}
            onRefreshHost={onRefreshHost}
          />
          <PeopleAndPrivacy active={active === 'privacy'} health={health} auditLogs={auditLogs} />
          <Updates active={active === 'updates'} health={health} />
        </div>
      </div>
    </div>
  );
}
