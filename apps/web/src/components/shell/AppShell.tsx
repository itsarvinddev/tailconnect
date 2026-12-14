import type { HealthResponse, TailnetStatusResponse } from '@tailassist/protocol';
import { Monitor, Radio, Settings, Users } from 'lucide-react';
import type { CSSProperties, ReactNode } from 'react';
import { macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
import { TailAssistLogo } from '../BrandLogo';
import { MacControlLimit } from '../capture/MacControlLimit';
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
  pendingTotal: number;
  remote?: boolean;
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  invite: ReactNode;
  children: ReactNode;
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
  pendingTotal,
  remote,
  health,
  tailnetStatus,
  invite,
  children,
}: ShellProps) {
  const { t } = useHostI18n();
  const title = t(pages.find((item) => item.key === page)?.label ?? 'home.computers');
  const offline = health?.status !== 'ok';
  const login = tailnetStatus?.mode === 'tailnet' && !tailnetStatus.ready;
  const limit = macControlLimit(health?.input_backend, health?.input_ready);
  const name =
    health?.machine_name || tailnetStatus?.hostname || health?.hostname || t('home.thisComputer');
  const dot = offline
    ? 'bg-danger'
    : login || limit || health?.input_ready === false
      ? 'bg-warn'
      : 'bg-live';
  const status = offline ? (
    t('home.offline')
  ) : login ? (
    t('home.signIn')
  ) : limit ? (
    <MacControlLimit limit={limit} />
  ) : health?.input_ready === false ? (
    t('home.setup')
  ) : (
    t('host.ready')
  );
  const navigation = (
    <nav aria-label={t('home.navigation')} className="grid grid-cols-3 gap-1 md:grid-cols-1">
      {pages.map(({ key, label, icon: Icon }) => (
        <Button
          key={key}
          variant="ghost"
          block
          aria-current={page === key ? 'page' : undefined}
          className={`h-auto! min-h-14 min-w-0 flex-col gap-1! px-1! py-1 text-[13px]! md:flex-row md:justify-start! md:gap-4! md:px-5! md:text-[19px]! ${page === key ? 'bg-accent text-accent-ink! hover:bg-accent-hover! hover:text-accent-ink!' : 'text-ink!'}`}
          onClick={() => onNavigate(key)}
        >
          <Icon size={20} strokeWidth={1.75} className="shrink-0" aria-hidden />
          <span className="max-w-full truncate" title={t(label)}>
            {t(label)}
          </span>
        </Button>
      ))}
    </nav>
  );
  const liveLabel = t(remote ? 'session.remoteSession' : 'home.live');
  const resume = onResume && (
    <Button
      onClick={onResume}
      aria-label={liveLabel}
      variant="ghost"
      className="max-w-[50%] gap-2! md:max-w-full px-2! text-live-text! md:w-full md:justify-start! md:px-5!"
      icon={<Radio className="shrink-0" size={18} />}
    >
      <span className="truncate md:hidden">{t('home.liveShort')}</span>
      <span className="hidden truncate md:inline" title={liveLabel}>
        {liveLabel}
      </span>
      {pendingTotal > 0 && (
        <span className="rounded-full bg-warn-soft px-2 text-warn-text tabular-nums">
          {pendingTotal}
        </span>
      )}
    </Button>
  );
  return (
    <div className="ta-home flex h-dvh flex-col overflow-hidden bg-canvas text-[15px] text-ink md:grid md:grid-cols-[288px_minmax(0,1fr)] md:grid-rows-[minmax(0,1fr)] xl:grid-cols-[324px_minmax(0,1fr)]">
      <aside className="hidden min-h-0 flex-col bg-rail md:flex">
        <MacDragStrip />
        <div className="flex min-h-0 flex-1 flex-col justify-between gap-8 overflow-y-auto px-4 pt-6 pb-7 [html[data-shell=mac]_&]:pt-2">
          <div>
            <div className="mb-8 flex items-center gap-2 px-2">
              <TailAssistLogo size={44} className="shrink-0" />
              <span className="text-[26px] font-semibold tracking-tight">{t('home.brand')}</span>
            </div>
            {navigation}
            {onResume && <div className="mt-2">{resume}</div>}
          </div>
          {invite}
          <Button
            variant="ghost"
            block
            onClick={onComputer}
            aria-haspopup="dialog"
            className="h-auto! min-w-0 justify-start! gap-3! px-3! py-2 text-left"
          >
            <Monitor size={24} strokeWidth={1.75} className="shrink-0" />
            <span className="min-w-0">
              <span className="block truncate text-lg text-ink" title={name}>
                {name}
              </span>
              <span className="flex items-center gap-2 text-[15px] font-normal">
                <span className={`size-2.5 shrink-0 rounded-full ${dot}`} />
                <span className="truncate">{status}</span>
              </span>
            </span>
          </Button>
        </div>
      </aside>
      <header className="shrink-0 bg-rail md:hidden">
        <MacDragStrip />
        <div className="flex h-16 items-center gap-2 px-4">
          <Button
            variant="ghost"
            iconOnly
            className="relative"
            aria-label={t('home.thisComputer')}
            onClick={onComputer}
          >
            <TailAssistLogo size={32} />
            <span className={`absolute right-0.5 bottom-1 size-2 rounded-full ${dot}`} />
          </Button>
          <h1 title={title} className="min-w-0 flex-1 truncate font-display text-[22px] font-bold">
            {title}
          </h1>
          {resume}
        </div>
      </header>
      {/* In the Mac window the top 28px belong to the title bar, which drags the window. */}
      <main
        key={page}
        className="min-h-0 min-w-0 flex-1 overflow-y-auto md:[html[data-shell=mac]_&]:pt-2"
      >
        {children}
      </main>
      <div className="shrink-0 bg-rail px-2 pt-1 pb-[max(4px,env(safe-area-inset-bottom))] md:hidden">
        {navigation}
      </div>
    </div>
  );
}
