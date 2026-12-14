import type { TailnetPeer } from '@tailassist/protocol';
import { Power, Search, Trash2, X } from 'lucide-react';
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
  onInvite: () => void;
  tools: ReactNode;
};

interface TileProps {
  name: string;
  picture?: LastSeenPicture;
  offline?: boolean;
  description: ReactNode;
  details: ReactNode;
  children: ReactNode;
}

function ComputerTile({ name, picture, offline, description, details, children }: TileProps) {
  const { t, locale } = useHostI18n();
  const [showDetails, setShowDetails] = useState(false);
  const illustration = illustrationFor(name) === 'laptop' ? laptop : monitor;
  return (
    <article className="min-w-0 rounded-card bg-surface shadow-card">
      <div className="relative aspect-[7/4]">
        <img
          className={`size-full rounded-media object-cover ${offline ? 'brightness-90' : ''}`}
          src={picture?.url ?? illustration}
          alt=""
        />
        {picture && (
          <span className="ta-chip-glass absolute top-4 left-4 rounded-full px-3 py-1.5 text-[15px] font-medium leading-5 tabular-nums">
            {t('home.lastSeen', { time: lastSeenTime(picture.at, locale) })}
          </span>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-3 px-4 pt-2.5 pb-3.5 sm:px-5">
        <div className="min-w-0 flex-[1_1_13rem]">
          <h2 className="font-display text-[22px] font-bold leading-tight sm:text-2xl">
            <Button
              variant="ghost"
              title={name}
              aria-haspopup="dialog"
              onClick={() => setShowDetails(true)}
              className="-mx-1.5 -my-1.5 w-full justify-start! px-1.5! text-left text-[length:inherit]! font-bold! text-ink! hover:text-accent-text!"
            >
              <bdi className="truncate">{name}</bdi>
            </Button>
          </h2>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-1.5 text-[15px] leading-5 text-ink-2 [overflow-wrap:anywhere]">
            {description}
          </div>
        </div>
        {children}
      </div>
      {showDetails && (
        <Dialog title={name} onClose={() => setShowDetails(false)}>
          {details}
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
  return (
    <>
      {peer.os && <span>{peer.os} ·</span>}
      <span className="inline-flex items-center gap-1.5">
        <span
          className={`size-2.5 shrink-0 rounded-full ${peer.online ? 'bg-live' : 'bg-ink-3'}`}
        />
        {peer.online ? t('home.online') : day ? t('home.offlineSince', { day }) : t('home.offline')}
      </span>
      {peer.online && peer.direct_addr && <span>· {t('home.direct')}</span>}
      {!peer.is_tailassist && <span>· {t('home.noApp')}</span>}
    </>
  );
}

const grid =
  'grid grid-cols-1 items-start gap-5 min-[1100px]:grid-cols-2 min-[1540px]:grid-cols-3 min-[1960px]:grid-cols-4';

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
  tools,
  error,
}: GalleryProps) {
  const { t } = useHostI18n();
  const [search, setSearch] = useState('');
  const [all, setAll] = useState(false);
  const [busy, setBusy] = useState('');
  const [message, setMessage] = useState<{ text: string; error?: boolean }>();
  const pictures = useLastSeenPictures();
  const ready = health?.status === 'ok';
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
  const visible = others
    .filter(
      (peer) =>
        (all || peer.is_tailassist || findWakeTarget(peer, targets)) &&
        [
          peer.hostname,
          peer.machine_name,
          peer.display_name,
          peer.os,
          peer.dns_name,
          ...(peer.tailnet_ips ?? []),
        ].some((value) => value?.toLowerCase().includes(query)),
    )
    .sort((a, b) => Number(b.online) - Number(a.online));
  const saved = savedTailcatHosts.filter((host) =>
    [host.label, host.address, host.hostOS].some((value) => value?.toLowerCase().includes(query)),
  );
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
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3 md:pb-2">
        <h1 className="hidden font-display text-[40px] leading-[48px] font-bold md:block">
          {t('home.computers')}
        </h1>
        <div className="relative w-full md:max-w-80">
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
            className="h-12 w-full rounded-full border border-line-strong bg-inset pr-4 pl-12 text-base placeholder:text-ink-2 md:text-[17px] focus:border-accent-border"
          />
        </div>
      </div>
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
      {!health && !error ? (
        <p role="status">{t('common.loading')}</p>
      ) : (
        visible.length === 0 &&
        saved.length === 0 &&
        (query ? (
          <div className="flex flex-wrap items-center gap-4">
            <p>{t('home.noMatches')}</p>
            <Button onClick={() => setSearch('')}>{t('home.clear')}</Button>
          </div>
        ) : (
          ready && (
            <div className="max-w-lg space-y-4">
              <img src={monitor} className="w-full rounded-media" alt="" />
              <p className="text-ink-2">
                {t(tailnetStatus?.mode === 'dev-local' ? 'home.localEmpty' : 'home.empty')}
              </p>
              <Button variant="primary" onClick={onInvite}>
                {t('home.inviteDevice')}
              </Button>
            </div>
          )
        ))
      )}
      {visible.length > 0 && (
        <div className={grid}>
          {visible.map((peer) => {
            const name = peer.machine_name?.trim() || peer.hostname || peer.display_name || peer.id;
            const own =
              !!tailnetStatus?.self_login &&
              peer.login_name?.toLowerCase() === tailnetStatus.self_login.toLowerCase();
            const target = findWakeTarget(peer, targets);
            const connectable =
              ready &&
              peer.online &&
              peer.is_tailassist &&
              (peer.dns_name || peer.tailnet_ips?.length);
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
                description={<ComputerStatus peer={peer} />}
                details={
                  <div className="space-y-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <ComputerStatus peer={peer} />
                      {own && <>· {t('home.own')}</>}
                    </div>
                    {peer.hostname !== name && <Address value={peer.hostname} />}
                    {peer.dns_name && <Address value={peer.dns_name} />}
                    {peer.tailnet_ips?.map((ip) => (
                      <Address key={ip} value={ip} />
                    ))}
                  </div>
                }
              >
                {connectable && (
                  <div className="flex flex-wrap gap-2 [&>button]:text-[15px]">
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
                  </div>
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
      {saved.length > 0 && (
        <section className="space-y-4 pt-3">
          <h2 className="font-display text-2xl font-bold">{t('home.saved')}</h2>
          <div className={grid}>
            {saved.map((host) => (
              <ComputerTile
                key={host.address}
                name={host.label}
                picture={pictures.get(lastSeenKey(host.label))}
                description={
                  <>
                    {host.hostOS && <span>{host.hostOS} ·</span>}
                    <span>
                      {host.unattended ? t('home.unattended') : t('host.tailcatModeApproval')}
                    </span>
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
      {failed && (
        <div className="flex flex-wrap items-center gap-3 text-warn-text">
          <p role="alert" data-selectable>
            {t('home.wakeError')}
          </p>
          <Button onClick={retry}>{t('common.retry')}</Button>
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {others.some((peer) => !peer.is_tailassist) && (
          <Button aria-pressed={all} onClick={() => setAll(!all)}>
            {all ? t('home.appOnly') : t('home.showAll', { count: others.length })}
          </Button>
        )}
        {tools}
      </div>
    </div>
  );
}
