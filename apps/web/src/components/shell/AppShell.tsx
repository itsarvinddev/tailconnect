import type { HealthResponse, TailnetStatusResponse } from '@tailassist/protocol';
import { ChevronRight, Monitor, Network, Radio, Settings, Users } from 'lucide-react';
import type { CSSProperties, ReactNode } from 'react';
import { macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
import { TailAssistLogo } from '../BrandLogo';
import { MacControlLimit } from '../capture/MacControlLimit';
import { CopyButton } from '../home/CopyButton';
import { Button } from '../ui/Button';

const pages = [
  { key: 'home', label: 'home.computers', icon: Monitor },
  { key: 'meetings', label: 'home.meetings', icon: Users },
  { key: 'settings', label: 'home.settings', icon: Settings },
] as const;

export type Page = (typeof pages)[number]['key'];
interface ShellProps {
  page: Page;
  onNavigate: (page: Page) => void;
  onResume?: () => void;
  onComputer: () => void;
  onNetwork?: () => void;
  pendingTotal: number;
  remote?: boolean;
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  setupReady: boolean;
  error: string | null;
  invite: ReactNode;
  children?: ReactNode;
}

function MacDragStrip() {
  return (
    <div
      aria-hidden="true"
      style={{ WebkitAppRegion: 'drag' } as CSSProperties}
      className="hidden h-7 shrink-0 bg-rail [html[data-shell=mac]_&]:block"
    />
  );
}

export function AppShell({
  page,
  onNavigate,
  onResume,
  onComputer,
  onNetwork,
  pendingTotal,
  remote,
  health,
  tailnetStatus,
  setupReady,
  error,
  invite,
  children,
}: ShellProps) {
  const { t } = useHostI18n();
  const title = t(pages.find((item) => item.key === page)?.label ?? 'home.computers');
  const loading = !health && !error;
  const offline = Boolean(error) || health?.status !== 'ok';
  const login = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;
  const limit = macControlLimit(health?.input_backend, health?.input_ready);
  const name = health?.machine_name || tailnetStatus?.hostname || health?.hostname;
  const address =
    tailnetStatus?.tailnet_ips?.find((ip) => !ip.includes(':')) ||
    tailnetStatus?.magic_dns_name ||
    tailnetStatus?.tailnet_ips?.[0];
  const dot = loading ? 'bg-ink-3' : offline ? 'bg-danger' : !setupReady ? 'bg-warn' : 'bg-live';
  const status = loading ? (
    t('common.loading')
  ) : offline ? (
    t('home.offline')
  ) : login ? (
    t('home.signIn')
  ) : limit ? (
    <MacControlLimit limit={limit} />
  ) : !setupReady ? (
    t('home.setup')
  ) : (
    t('host.ready')
  );

  const navigation = (
    <nav
      aria-label={t('home.navigation')}
      className="grid grid-cols-[repeat(3,auto)] gap-1 md:grid-cols-1"
    >
      {pages.map(({ key, label, icon: Icon }) => (
        <Button
          key={key}
          variant="ghost"
          block
          aria-current={page === key ? 'page' : undefined}
          className={`h-auto! min-h-14 min-w-0 flex-col gap-1! px-1! py-1 text-[13px]! max-[360px]:text-xs! md:min-h-12 md:flex-row md:justify-start! md:gap-3.5! md:px-4! md:text-base! xl:text-[17px]! ${page === key ? 'bg-accent-soft text-accent-text! hover:bg-accent-soft!' : 'text-ink!'}`}
          onClick={() => onNavigate(key)}
        >
          <Icon size={21} strokeWidth={1.8} className="shrink-0" aria-hidden />
          <span className="max-w-full whitespace-normal [overflow-wrap:anywhere]">{t(label)}</span>
        </Button>
      ))}
    </nav>
  );
  const liveLabel = t(remote ? 'session.remoteSession' : 'home.live');
  const resume = onResume && (
    <Button
      onClick={onResume}
      title={liveLabel}
      variant="ghost"
      className="min-w-0 gap-2! px-2! text-live-text! md:w-full md:justify-start! md:px-4!"
      icon={<Radio className="shrink-0" size={18} />}
    >
      <span className="truncate md:hidden">{t('home.liveShort')}</span>
      <span className="hidden truncate md:inline">{liveLabel}</span>
      {pendingTotal > 0 && (
        <span className="rounded-full bg-warn-soft px-2 text-warn-text tabular-nums">
          {pendingTotal}
        </span>
      )}
    </Button>
  );
  return (
    <div className="ta-home flex h-dvh flex-col overflow-hidden bg-canvas text-[15px] text-ink md:grid md:grid-cols-[248px_minmax(0,1fr)] md:grid-rows-[minmax(0,1fr)] lg:grid-cols-[268px_minmax(0,1fr)] xl:grid-cols-[288px_minmax(0,1fr)] min-[1536px]:grid-cols-[316px_minmax(0,1fr)]">
      <aside className="hidden min-h-0 flex-col border-r border-line bg-rail md:flex">
        <MacDragStrip />
        <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 pt-6 pb-5 [html[data-shell=mac]_&]:pt-2">
          <div>
            <div className="mb-7 flex items-center gap-2.5 px-2">
              <TailAssistLogo size={40} className="shrink-0" />
              <span className="text-[25px] font-bold tracking-tight">{t('home.brand')}</span>
            </div>
            {navigation}
            {onResume && <div className="mt-2">{resume}</div>}
          </div>
          {onNetwork && (
            <div className="border-y border-line-strong py-3">
              <Button
                block
                variant="ghost"
                className="h-auto! min-h-11 justify-start! gap-3.5! whitespace-normal! text-left text-[15px]! text-ink!"
                icon={<Network size={20} className="shrink-0" />}
                onClick={onNetwork}
                aria-haspopup="dialog"
                title={t('host.networkTools')}
              >
                {t('home.network')}
              </Button>
            </div>
          )}
          {invite}
          <div className="mt-auto border-t border-line-strong pt-4">
            <Button
              variant="ghost"
              block
              onClick={onComputer}
              aria-haspopup="dialog"
              className="h-auto! min-w-0 justify-start! gap-2! rounded-xl! px-2! py-1.5 text-left"
            >
              <span className="min-w-0 flex-1">
                <span className="mb-2 block text-sm font-medium text-ink-2">
                  {t('home.thisComputer')}
                </span>
                {name && (
                  <span className="flex items-center gap-2 text-base text-ink">
                    <Monitor size={19} className="shrink-0" />
                    <bdi className="truncate" title={name}>
                      {name}
                    </bdi>
                  </span>
                )}
                <span className="mt-1 flex items-center gap-2 whitespace-normal text-sm font-normal">
                  <span className={`size-2.5 shrink-0 rounded-full ${dot}`} />
                  {status}
                </span>
              </span>
              <ChevronRight size={18} className="shrink-0" />
            </Button>
            {address && !offline && !login && (
              <div className="mt-2 flex flex-wrap items-center rounded-xl border border-line-strong bg-canvas pl-3">
                <bdi
                  data-selectable
                  title={address}
                  className="min-w-0 flex-1 truncate tabular-nums"
                >
                  {address}
                </bdi>
                <CopyButton value={address} />
              </div>
            )}
          </div>
        </div>
      </aside>
      <header className="shrink-0 bg-rail md:hidden">
        <MacDragStrip />
        <div className="flex min-h-15 items-center gap-1 px-3">
          <Button
            variant="ghost"
            iconOnly
            className="relative"
            aria-label={t('home.thisComputer')}
            onClick={onComputer}
            aria-haspopup="dialog"
          >
            <TailAssistLogo size={32} />
            <span className={`absolute right-0 bottom-0 size-2 rounded-full ${dot}`} />
          </Button>
          <h1
            title={title}
            className="min-w-0 flex-1 truncate pl-1 font-display text-xl font-bold max-[360px]:text-[17px]"
          >
            {title}
          </h1>
          {resume}
          {onNetwork && (
            <Button
              variant="ghost"
              iconOnly
              aria-label={t('home.network')}
              aria-haspopup="dialog"
              onClick={onNetwork}
            >
              <Network size={20} />
            </Button>
          )}
        </div>
      </header>
      <main
        key={page}
        className="min-h-0 min-w-0 flex-1 overflow-y-auto md:[html[data-shell=mac]_&]:pt-2"
      >
        {children}
      </main>
      <div className="shrink-0 border-t border-line bg-rail px-1.5 pt-1 pb-[max(4px,env(safe-area-inset-bottom))] md:hidden">
        {navigation}
      </div>
    </div>
  );
}
