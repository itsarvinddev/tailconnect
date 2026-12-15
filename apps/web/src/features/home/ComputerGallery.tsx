import type { TailnetPeer } from '@tailassist/protocol';
import {
  ChevronRight,
  LayoutGrid,
  List,
  Plus,
  Power,
  RefreshCw,
  Search,
  Trash2,
  X,
} from 'lucide-react';
import { type ReactNode, useState } from 'react';
import laptop from '../../assets/plates/glass-laptop.webp';
import monitor from '../../assets/plates/glass-monitor.webp';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { Button } from '../../components/ui/Button';
import { useHostI18n } from '../../lib/i18n';
import { type LastSeenPicture, lastSeenKey, useLastSeenPictures } from '../../lib/lastSeen';
import { findWakeTarget, illustrationFor, isSelf, lastSeenTime, offlineSince } from './computers';
import type { HomeViewProps } from './HomeView';
import { useWakeTargets, wakeComputer } from './wake';

type GalleryProps = Pick<
  HomeViewProps,
  | 'health'
  | 'peers'
  | 'tailnetStatus'
  | 'onDirectRemotePeer'
  | 'onConnectPeer'
  | 'onConnectTailcat'
  | 'onRemoveSavedTailcat'
  | 'savedTailcatHosts'
  | 'error'
> & {
  onRefresh?: HomeViewProps['onRefresh'];
  onInvite: () => void;
  tools: ReactNode;
};

interface TileProps {
  name: string;
  picture?: LastSeenPicture;
  offline?: boolean;
  description: string;
  status: ReactNode;
  address?: string;
  details: ReactNode;
  children: ReactNode;
}

function ComputerTile({
  name,
  picture,
  offline,
  description,
  status,
  address,
  details,
  children,
}: TileProps) {
  const { t, locale } = useHostI18n();
  const [showDetails, setShowDetails] = useState(false);
  const kind = illustrationFor(name);
  const illustration = kind === 'laptop' ? laptop : monitor;
  return (
    <article className="ta-device-line relative min-w-0 bg-surface">
      <div className="ta-identity ta-device-button min-w-0">
        <img
          className="ta-device-image rounded-[10px] object-cover"
          data-offline={offline || undefined}
          data-illustration={picture ? undefined : kind}
          src={picture?.url ?? illustration}
          alt=""
        />
        <div className="min-w-0">
          <h2 className="ta-device-name font-display font-bold leading-tight">
            <button
              type="button"
              aria-haspopup="dialog"
              title={name}
              className="block w-full text-left hover:text-accent-text"
              onClick={() => setShowDetails(true)}
            >
              <bdi className="block truncate">{name}</bdi>
              <ChevronRight aria-hidden className="ta-device-chevron" size={20} />
            </button>
          </h2>
          {description && (
            <p className="mt-1 text-sm leading-snug text-ink-2 [overflow-wrap:anywhere]">
              {description}
            </p>
          )}
          {picture && (
            <p className="text-[13px] text-ink-2 tabular-nums">
              {t('home.lastSeen', { time: lastSeenTime(picture.at, locale) })}
            </p>
          )}
        </div>
      </div>
      <div className="ta-device-status text-sm leading-snug [overflow-wrap:anywhere]">{status}</div>
      {address && (
        <bdi data-selectable title={address} className="ta-device-address truncate tabular-nums">
          {address}
        </bdi>
      )}
      <div className="ta-device-actions">{children}</div>
      {showDetails && (
        <Dialog title={name} onClose={() => setShowDetails(false)}>
          <div className="space-y-2">
            <p className="text-ink-2 [overflow-wrap:anywhere]">{description}</p>
            {status}
            {details}
          </div>
        </Dialog>
      )}
    </article>
  );
}

function Address({ value }: { value: string }) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <span data-selectable className="min-w-0 flex-1 break-all tabular-nums">
        {value}
      </span>
      <CopyButton value={value} />
    </div>
  );
}

function ComputerStatus({ peer }: { peer: TailnetPeer }) {
  const { t, locale } = useHostI18n();
  const day = !peer.online && offlineSince(peer.last_seen, locale);
  const route = peer.direct_addr ? t('home.direct') : peer.relay ? t('session.relay') : '';
  return (
    <>
      <span className={`flex items-center gap-2 ${peer.online ? 'font-semibold' : 'text-ink-2'}`}>
        <span
          className={`size-2.5 shrink-0 rounded-full ${peer.online ? 'bg-live' : 'bg-ink-3'}`}
        />
        {peer.online ? t('home.online') : day ? t('home.offlineSince', { day }) : t('home.offline')}
      </span>
      {!peer.is_tailassist ? (
        <span className="text-ink-2">{t('home.noApp')}</span>
      ) : (
        peer.online && route && <span className="ta-route text-ink-2">{route}</span>
      )}
    </>
  );
}

const layoutKey = 'tailassist.computerView';
function initialGrid() {
  try {
    return localStorage.getItem(layoutKey) === 'grid';
  } catch {
    return false;
  }
}

const filters = ['all', 'online', 'offline'] as const;

export function ComputerGallery({
  health,
  peers,
  tailnetStatus,
  savedTailcatHosts = [],
  onConnectPeer,
  onDirectRemotePeer,
  onConnectTailcat,
  onRemoveSavedTailcat,
  onInvite,
  onRefresh,
  tools,
  error,
}: GalleryProps) {
  const { t, locale } = useHostI18n();
  const [filter, setFilter] = useState<(typeof filters)[number]>('all');
  const [grid, setGrid] = useState(initialGrid);
  const [refreshing, setRefreshing] = useState(false);
  const changeView = (showGrid: boolean) => {
    setGrid(showGrid);
    try {
      localStorage.setItem(layoutKey, showGrid ? 'grid' : 'list');
    } catch {
      // Keep the choice for this view when storage is unavailable.
    }
  };
  const [search, setSearch] = useState('');
  const [all, setAll] = useState(false);
  const [busy, setBusy] = useState('');
  const [message, setMessage] = useState<{ text: string; error?: boolean }>();
  const pictures = useLastSeenPictures();
  const ready = !error && health?.status === 'ok';
  const others = peers.filter((peer) => !isSelf(peer, tailnetStatus));
  const offlineIds = ready
    ? others
        .filter((peer) => !peer.online)
        .map((peer) => peer.id)
        .sort()
        .join(',')
    : '';
  const { targets, failed, retry } = useWakeTargets(offlineIds);
  const query = search.trim().toLowerCase();
  const eligible = others.filter((peer) => peer.is_tailassist || findWakeTarget(peer, targets));
  const scoped = all ? others : eligible;
  const online = scoped.filter((peer) => peer.online).length;
  const visible = scoped
    .filter(
      (peer) =>
        (filter === 'all' || (filter === 'online') === peer.online) &&
        [
          peer.hostname,
          peer.machine_name,
          peer.display_name,
          peer.login_name,
          peer.os,
          peer.dns_name,
          ...(peer.tailnet_ips ?? []),
        ].some((value) => value?.toLowerCase().includes(query)),
    )
    .sort((a, b) => Number(b.online) - Number(a.online));
  // Saved hosts have no presence feed, so never infer their online state.
  const saved =
    filter === 'all'
      ? savedTailcatHosts.filter((host) =>
          [host.label, host.address, host.hostOS].some((value) =>
            value?.toLowerCase().includes(query),
          ),
        )
      : [];
  const hasDevices = scoped.length > 0 || savedTailcatHosts.length > 0;
  const canFilter = scoped.length > 0 || filter !== 'all';
  const canSearch = hasDevices || !!search;
  const layout = grid ? 'ta-device-grid' : 'ta-device-list';
  const run = async (
    id: string,
    action: () => Promise<string | undefined> | Promise<void>,
    fallback: string,
  ) => {
    if (busy) return;
    setMessage(undefined);
    setBusy(id);
    try {
      const text = await action();
      if (text) {
        const notice = { text };
        setMessage(notice);
        window.setTimeout(() => setMessage((prev) => (prev === notice ? undefined : prev)), 4000);
      }
    } catch (err) {
      setMessage({
        text: err instanceof Error && err.message ? err.message : fallback,
        error: true,
      });
    } finally {
      setBusy('');
    }
  };
  const connectLabel = (id: string, label: string) => (busy === id ? t('home.connecting') : label);
  return (
    <div className="ta-directory space-y-4 md:space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h1 className="hidden font-display text-[32px] leading-tight font-bold md:block xl:text-[36px]">
            {t('home.computers')}
          </h1>
          {ready && scoped.length > 0 && (
            <p className="flex items-center gap-2 text-sm tabular-nums md:mt-1 md:text-base">
              <span
                className={`size-2.5 shrink-0 rounded-full ${online ? 'bg-live' : 'bg-ink-3'}`}
              />
              {t('home.onlineCount', { online, total: scoped.length })}
            </p>
          )}
        </div>
        {ready && (
          <div className="flex max-w-full items-center gap-2 md:gap-3">
            {onRefresh && (
              <Button
                variant="ghost"
                iconOnly
                className="rounded-xl! border border-line-strong text-ink!"
                aria-label={t('host.refresh')}
                title={t('host.refresh')}
                disabled={refreshing}
                onClick={async () => {
                  setRefreshing(true);
                  try {
                    await onRefresh();
                  } finally {
                    setRefreshing(false);
                  }
                }}
              >
                <RefreshCw size={18} className={refreshing ? 'motion-safe:animate-spin' : ''} />
              </Button>
            )}
            <Button
              variant="ghost"
              aria-haspopup="dialog"
              className="h-auto! min-h-10 min-w-0 shrink! rounded-xl! border border-accent-text px-3! py-1.5 whitespace-normal! text-accent-text! md:px-4! md:text-[15px]!"
              icon={<Plus className="shrink-0" size={18} />}
              onClick={onInvite}
            >
              {t('home.inviteDevice')}
            </Button>
          </div>
        )}
      </div>
      {ready && canSearch && (
        <div className="ta-directory-tools">
          <div className="relative min-w-0 flex-1">
            <Search
              size={20}
              strokeWidth={1.75}
              className="pointer-events-none absolute top-1/2 left-4 -translate-y-1/2 text-ink-2"
            />
            <input
              type="search"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              placeholder={t('home.search')}
              aria-label={t('home.search')}
              className="h-11 w-full rounded-full border border-line-strong bg-inset pr-4 pl-11 text-base placeholder:text-ink-2 focus:border-accent-border"
            />
          </div>
          <div className="ta-directory-switches">
            {canFilter && (
              <div className="ta-presence flex rounded-full border border-line-strong bg-inset p-0.5">
                {filters.map((value) => (
                  <Button
                    key={value}
                    aria-pressed={filter === value}
                    variant={filter === value ? 'primary' : 'ghost'}
                    className="h-auto! min-h-9 min-w-0 shrink! grow px-3 py-1 whitespace-normal! [overflow-wrap:anywhere]"
                    onClick={() => setFilter(value)}
                  >
                    {t(`home.${value}`)}
                  </Button>
                ))}
              </div>
            )}
            <div className="ml-auto flex rounded-xl border border-line bg-surface p-0.5">
              {[List, LayoutGrid].map((Icon, index) => {
                const selected = grid === Boolean(index);
                const label = t(index ? 'home.grid' : 'home.list');
                return (
                  <Button
                    key={label}
                    aria-label={label}
                    title={label}
                    aria-pressed={selected}
                    iconOnly
                    variant="ghost"
                    className={`h-9! rounded-[9px]! ${selected ? 'bg-accent-soft text-accent-text!' : ''}`}
                    onClick={() => changeView(Boolean(index))}
                  >
                    <Icon size={19} />
                  </Button>
                );
              })}
            </div>
          </div>
        </div>
      )}
      {message && (
        <div
          role={message.error ? 'alert' : 'status'}
          className={`sticky top-2 z-10 flex items-center gap-3 rounded-card bg-surface py-1 pr-1 pl-4 shadow-dock ${message.error ? 'text-danger-text' : 'text-live-text'}`}
        >
          <span data-selectable className="min-w-0 flex-1 break-words">
            {message.text}
          </span>
          <Button
            variant="ghost"
            iconOnly
            aria-label={t('common.close')}
            onClick={() => setMessage(undefined)}
          >
            <X size={16} />
          </Button>
        </div>
      )}
      {!health && !error && <p role="status">{t('common.loading')}</p>}
      {ready &&
        visible.length === 0 &&
        saved.length === 0 &&
        (query || filter !== 'all' ? (
          <div className="flex flex-wrap items-center gap-4">
            <p role="status">{t(query ? 'home.noMatches' : 'home.noFiltered')}</p>
            <Button
              onClick={() => {
                setSearch('');
                setFilter('all');
              }}
            >
              {t(filter === 'all' ? 'home.clear' : 'home.reset')}
            </Button>
          </div>
        ) : (
          <div className="mx-auto max-w-sm space-y-4 py-8 text-center">
            <img
              data-illustration="monitor"
              src={monitor}
              className="mx-auto w-44 rounded-2xl"
              alt=""
            />
            <p className="text-ink-2">
              {t(tailnetStatus?.mode === 'dev-local' ? 'home.localEmpty' : 'home.empty')}
            </p>
          </div>
        ))}
      {ready && visible.length > 0 && (
        <div className={layout}>
          {!grid && (
            <div
              aria-hidden
              className="ta-device-line ta-device-labels bg-inset text-sm font-semibold text-ink-2"
            >
              <span>{t('home.computer')}</span>
              <span>{t('home.status')}</span>
              <span>{t('home.address')}</span>
            </div>
          )}
          {visible.map((peer) => {
            const name = peer.machine_name?.trim() || peer.hostname || peer.display_name || peer.id;
            const own =
              !!tailnetStatus?.self_login &&
              peer.login_name?.toLowerCase() === tailnetStatus.self_login.toLowerCase();
            const address =
              peer.tailnet_ips?.find((ip) => !ip.includes(':')) ||
              peer.dns_name ||
              peer.tailnet_ips?.[0];
            const target = findWakeTarget(peer, targets);
            const connectable = ready && peer.online && peer.is_tailassist && address;
            const direct = own && peer.can_remote_control !== false && onDirectRemotePeer;
            const picture =
              pictures.get(lastSeenKey(peer.hostname)) ??
              pictures.get(lastSeenKey(peer.machine_name)) ??
              pictures.get(lastSeenKey(peer.display_name));
            const viewId = `view:${peer.id}`;
            const controlId = `control:${peer.id}`;
            const failure = t('home.unreachable', { name });
            return (
              <ComputerTile
                key={peer.id}
                name={name}
                picture={picture}
                offline={!peer.online}
                description={[peer.os, own ? t('home.own') : peer.display_name || peer.login_name]
                  .filter(Boolean)
                  .join(' · ')}
                status={<ComputerStatus peer={peer} />}
                address={address}
                details={
                  <div className="space-y-2">
                    {peer.login_name && <p className="break-all">{peer.login_name}</p>}
                    {peer.hostname !== name && <Address value={peer.hostname} />}
                    {peer.dns_name && <Address value={peer.dns_name} />}
                    {peer.tailnet_ips?.map((ip) => (
                      <Address key={ip} value={ip} />
                    ))}
                  </div>
                }
              >
                {peer.online && peer.is_tailassist && !address && (
                  <span className="text-sm text-warn-text [overflow-wrap:anywhere]">
                    {t('home.noAddress', { name })}
                  </span>
                )}
                {connectable && (
                  <>
                    {direct && (
                      <Button
                        variant="primary"
                        disabled={!!busy}
                        onClick={() => void run(controlId, () => direct(peer), failure)}
                      >
                        {connectLabel(controlId, t('home.connect'))}
                      </Button>
                    )}
                    <Button
                      variant={direct ? 'quiet' : 'primary'}
                      disabled={!!busy}
                      onClick={() => void run(viewId, () => onConnectPeer(peer), failure)}
                    >
                      {connectLabel(viewId, t(direct ? 'home.view' : 'home.join'))}
                    </Button>
                  </>
                )}
                {ready && target && (
                  <Button
                    disabled={!!busy}
                    icon={<Power size={18} />}
                    onClick={() =>
                      void run(
                        peer.id,
                        async () => t('host.wakeSent', { via: await wakeComputer(target) }),
                        t('host.wakeFailed'),
                      )
                    }
                  >
                    {busy === peer.id ? t('common.loading') : t('home.wake')}
                  </Button>
                )}
              </ComputerTile>
            );
          })}
        </div>
      )}
      {ready && saved.length > 0 && (
        <section className="space-y-4 pt-3">
          <h2 className="font-display text-2xl font-bold">{t('home.saved')}</h2>
          <div className={layout}>
            {saved.map((host) => (
              <ComputerTile
                key={host.address}
                name={host.label}
                picture={pictures.get(lastSeenKey(host.label))}
                description={[host.hostOS, t('home.tailcat')].filter(Boolean).join(' · ')}
                status={
                  <>
                    <span>
                      {host.unattended ? t('home.unattended') : t('host.tailcatModeApproval')}
                    </span>
                    {Number.isFinite(Date.parse(host.lastConnectedAt)) && (
                      <p className="text-ink-2">
                        {t('home.lastConnected', {
                          time: lastSeenTime(Date.parse(host.lastConnectedAt), locale),
                        })}
                      </p>
                    )}
                  </>
                }
                details={<Address value={host.address} />}
              >
                <div className="flex flex-wrap items-center gap-1">
                  {ready && onConnectTailcat && (
                    <Button
                      variant="primary"
                      disabled={!!busy}
                      onClick={() =>
                        void run(
                          host.address,
                          () => onConnectTailcat(host.address, { label: host.label }),
                          t('home.unreachable', { name: host.label }),
                        )
                      }
                    >
                      {connectLabel(host.address, t('home.connect'))}
                    </Button>
                  )}
                  {onRemoveSavedTailcat && (
                    <Button
                      variant="ghost"
                      iconOnly
                      disabled={!!busy}
                      aria-label={t('home.remove', { name: host.label })}
                      onClick={() => onRemoveSavedTailcat(host.address)}
                    >
                      <Trash2 size={16} />
                    </Button>
                  )}
                </div>
              </ComputerTile>
            ))}
          </div>
        </section>
      )}
      {ready && failed && (
        <div className="flex flex-wrap items-center gap-3 text-warn-text">
          <p role="alert" data-selectable>
            {t('home.wakeError')}
          </p>
          <Button onClick={retry}>{t('common.retry')}</Button>
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {ready && (all || eligible.length < others.length) && (
          <Button
            variant="ghost"
            className="px-2! text-accent-text! underline underline-offset-4"
            aria-pressed={all}
            onClick={() => setAll(!all)}
          >
            {all ? t('home.appOnly') : t('home.showAll', { count: others.length })}
          </Button>
        )}
        {tools}
      </div>
    </div>
  );
}
