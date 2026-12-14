import type {
  AuditLogEntry,
  CaptureStatusResponse,
  HealthResponse,
  SystemReadinessResponse,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import {
  CircleCheck,
  Download,
  Image,
  Monitor,
  MousePointer2,
  Network,
  Palette,
  RefreshCw,
  Users,
} from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { DisplayManagerPanel } from '../../components/capture/DisplayManagerPanel';
import { HostServicesPanel } from '../../components/capture/HostServicesPanel';
import { ActionError } from '../../components/ui/ActionError';
import { Button } from '../../components/ui/Button';
import { SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { Appearance } from './Appearance';
import { CapturePanel } from './CapturePanel';
import { NetworkSettings } from './NetworkSettings';
import { PeopleAndPrivacy } from './PeopleAndPrivacy';
import { RemoteSettings } from './RemoteSettings';
import { Updates } from './Updates';

interface SettingsPanelProps {
  health: HealthResponse | null;
  tailnetStatus?: TailnetStatusResponse | null;
  auditLogs?: AuditLogEntry[];
  onRefreshHost?: () => Promise<void>;
}

const sections = [
  ['appearance', Palette],
  ['computer', Monitor],
  ['remote', MousePointer2],
  ['quality', Image],
  ['network', Network],
  ['privacy', Users],
  ['updates', Download],
] as const;
type Section = (typeof sections)[number][0];

export function SettingsPanel({
  health,
  tailnetStatus = null,
  auditLogs = [],
  onRefreshHost,
}: SettingsPanelProps) {
  const { t } = useHostI18n();
  const [active, setActive] = useState<Section>('appearance');
  const top = useRef<HTMLDivElement>(null);
  const [readiness, setReadiness] = useState<SystemReadinessResponse | null>(null);
  const [readinessLoading, setReadinessLoading] = useState(true);
  const [captureStatus, setCaptureStatus] = useState<CaptureStatusResponse | null>(null);
  const [failed, setFailed] = useState<unknown>(null);
  const [opening, setOpening] = useState('');
  const [openError, setOpenError] = useState<unknown>();

  const loadReadiness = useCallback(async () => {
    setReadinessLoading(true);
    setFailed(null);
    setOpenError(undefined);
    try {
      const [next, cap] = await Promise.all([
        api.getSystemReadiness(),
        api.getCaptureStatus().catch(() => null),
      ]);
      setReadiness(next);
      if (cap) setCaptureStatus(cap);
    } catch (err) {
      setFailed(err ?? true);
    } finally {
      setReadinessLoading(false);
    }
  }, []);
  useEffect(() => {
    void loadReadiness();
  }, [loadReadiness]);

  async function openSettings(id: string) {
    setOpening(id);
    setOpenError(undefined);
    try {
      const result = await api.openSystemSettings(
        id === 'remote_input' ? 'accessibility' : 'screen_recording',
      );
      if (!result.opened) setOpenError(true);
    } catch (err) {
      setOpenError(err ?? true);
    } finally {
      setOpening('');
    }
  }

  return (
    <div
      ref={top}
      className="w-full max-w-[1300px] shrink-0 px-4 py-5 text-ink [overflow-wrap:anywhere] sm:px-7 sm:py-7 xl:px-9"
    >
      <h1 className="mb-7 hidden font-display text-[40px] font-bold leading-tight tracking-tight md:block">
        {t('settings.title')}
      </h1>
      <div className="grid min-w-0 grid-cols-1 items-start gap-4 lg:grid-cols-[13rem_minmax(0,1fr)] lg:gap-6 xl:grid-cols-[15rem_minmax(0,1fr)] xl:gap-9">
        <nav
          aria-label={t('settings.title')}
          className="-mx-1 flex min-w-0 gap-1 overflow-x-auto p-1 lg:sticky lg:top-5 lg:flex-col lg:overflow-visible"
        >
          {sections.map(([id, Icon]) => (
            <Button
              key={id}
              aria-current={active === id ? 'page' : undefined}
              variant={active === id ? 'primary' : 'ghost'}
              icon={<Icon size={19} className="shrink-0" aria-hidden />}
              className="min-h-11 gap-3! text-left text-[15px]! motion-reduce:transition-none lg:h-auto! lg:min-h-12 lg:justify-start! lg:whitespace-normal! lg:py-2"
              onClick={(event) => {
                setActive(id);
                event.currentTarget.scrollIntoView({ block: 'nearest', inline: 'nearest' });
                top.current?.scrollIntoView({ block: 'start' });
              }}
            >
              {t(`settings.${id}`)}
            </Button>
          ))}
        </nav>
        <div className="min-w-0 space-y-5">
          {active === 'appearance' && <Appearance />}
          {active === 'computer' && (
            <>
              <SettingsGroup
                title={t('settings.permissions')}
                action={
                  <Button
                    disabled={readinessLoading}
                    onClick={loadReadiness}
                    icon={
                      <RefreshCw
                        size={16}
                        aria-hidden
                        className={readinessLoading ? 'motion-safe:animate-spin' : ''}
                      />
                    }
                  >
                    {t('host.refresh')}
                  </Button>
                }
              >
                {failed !== null && (
                  <ActionError
                    message={t('settings.loadError')}
                    detail={failed}
                    retry={loadReadiness}
                  />
                )}
                {openError !== undefined && (
                  <ActionError message={t('settings.openError')} detail={openError} />
                )}
                {readinessLoading ? (
                  <p role="status" className="text-ink-2">
                    {t('common.loading')}
                  </p>
                ) : readiness?.checks?.length ? (
                  <>
                    <p className={readiness.all_ready ? 'text-live-text' : 'text-warn-text'}>
                      {t(readiness.all_ready ? 'settings.allReady' : 'settings.needsAction')}
                    </p>
                    {readiness.checks.map((check) => (
                      <SettingRow
                        key={check.id}
                        title={check.title}
                        description={
                          <>
                            <p data-selectable>{check.detail}</p>
                            {check.guidance && (
                              <div className="mt-1 space-y-2">
                                <p data-selectable>{check.guidance}</p>
                                {(check.id === 'remote_input' || check.id === 'screen_capture') && (
                                  <Button
                                    disabled={!!opening}
                                    onClick={() => openSettings(check.id)}
                                  >
                                    {opening === check.id
                                      ? t('common.loading')
                                      : t(
                                          check.id === 'remote_input'
                                            ? 'settings.accessibility'
                                            : 'settings.screenRecording',
                                        )}
                                  </Button>
                                )}
                              </div>
                            )}
                          </>
                        }
                      >
                        <span
                          className={`inline-flex items-center gap-1.5 text-sm font-medium ${check.ready ? 'text-live-text' : check.required ? 'text-warn-text' : 'text-ink-2'}`}
                        >
                          {check.ready && <CircleCheck aria-hidden size={16} />}
                          {t(
                            check.ready
                              ? 'settings.ready'
                              : check.required
                                ? 'settings.needsAction'
                                : 'settings.optional',
                          )}
                        </span>
                      </SettingRow>
                    ))}
                  </>
                ) : (
                  !failed && <p className="text-ink-2">{t('settings.noChecks')}</p>
                )}
              </SettingsGroup>
              <CapturePanel>
                <DisplayManagerPanel />
              </CapturePanel>
              <CapturePanel>
                <HostServicesPanel />
              </CapturePanel>
            </>
          )}
          <RemoteSettings active={active} readiness={readiness} captureStatus={captureStatus} />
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
