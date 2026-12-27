import type { Room, TailnetStatusResponse } from '@tailconnect/protocol';
import {
  ExternalLink,
  Globe,
  Link2,
  LockKeyhole,
  QrCode,
  Radio,
  SlidersHorizontal,
} from 'lucide-react';
import { type ReactNode, useMemo, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { openExternalWithFallback } from '../../components/onboarding/setupChecklist';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { generateQRMatrix, qrMatrixToSVG } from '../../lib/qrcode';

export function formatPin(pin: string) {
  return pin.replace(/^(\d{3})(\d{3})$/, '$1 $2');
}

export function usePreference(key: string) {
  const [enabled, setEnabled] = useState(() => {
    try {
      return localStorage.getItem(key) !== 'false';
    } catch {
      return true;
    }
  });
  return [
    enabled,
    (value: boolean) => {
      setEnabled(value);
      try {
        localStorage.setItem(key, String(value));
      } catch {}
    },
  ] as const;
}

interface InviteProps {
  room?: Room;
  status: TailnetStatusResponse | null;
  actions: ReactNode;
  ready: boolean;
  publicDefault?: boolean;
  publicSetup?: boolean;
  requirePin?: boolean;
  onOptions: (anchor: HTMLElement) => void;
  onQr: () => void;
}

export function publicSetupStep(reply: { ready?: boolean; url?: string } | null): {
  state?: 'waiting' | 'manual';
  open?: string;
  refresh?: boolean;
} {
  if (reply?.ready) return { refresh: true };
  if (reply?.url) return { state: 'waiting', open: reply.url };
  return { state: 'manual' };
}

export function inviteScope(room: Room, status: TailnetStatusResponse | null) {
  if (room.mode === 'tailcat') return 'home.tailcat';
  if (room.mode === 'direct_network' || status?.mode === 'dev-local') return 'home.local';
  if (room.mode === 'guest_funnel' && status?.funnel_active && status.funnel_url)
    return 'home.public';
  if (status?.mode === 'tailnet' && status.ready && status.magic_dns_name)
    return 'home.privateLink';
  return 'home.unknown';
}

export function Invite({
  room,
  status,
  actions,
  ready,
  onOptions,
  onQr,
  publicDefault,
  publicSetup,
  requirePin,
}: InviteProps) {
  const { t } = useHostI18n();
  const needsPin = room ? room.require_pin !== false : requirePin;
  const pin = needsPin && room?.pin;
  const scope = room
    ? inviteScope(room, status)
    : publicDefault
      ? 'home.public'
      : status?.mode === 'dev-local'
        ? 'home.local'
        : status?.ready
          ? 'home.privateLink'
          : 'home.unknown';
  const Icon = scope === 'home.public' ? Globe : LockKeyhole;
  return (
    <section className="relative min-w-0 md:px-1 md:pt-2">
      <div className="flex items-center justify-between gap-2">
        <h2
          className={`text-base font-semibold md:text-lg ${ready && !room ? 'max-md:sr-only' : ''}`}
        >
          {t('home.invite')}
        </h2>
        <Button
          variant="ghost"
          iconOnly
          className={ready && !room ? 'max-md:absolute max-md:top-0 max-md:right-0' : undefined}
          aria-label={t('home.options')}
          title={t('home.options')}
          aria-haspopup="dialog"
          onClick={(event) => onOptions(event.currentTarget)}
        >
          <SlidersHorizontal size={18} />
        </Button>
      </div>
      {ready && (
        <div className="space-y-2 text-sm text-ink-2">
          {room ? (
            <p className="break-words font-medium text-ink">{room.title || t('home.live')}</p>
          ) : (
            <p className="hidden md:block">{t('home.startForLink')}</p>
          )}
          <p
            className={`flex items-start gap-2 text-[13px] ${!room ? 'max-md:min-h-11 max-md:items-center max-md:pr-12' : ''} ${scope === 'home.public' ? 'text-accent-text' : ''}`}
          >
            <Icon aria-hidden size={15} className="mt-0.5 shrink-0" />
            <span>
              {t(scope)} · {t(needsPin ? 'home.pinOn' : 'home.noPin')}
            </span>
          </p>
          {publicSetup && !room && (
            <Button
              variant="ghost"
              aria-haspopup="dialog"
              className="h-auto! min-h-9 px-0! text-left whitespace-normal! text-accent-text! underline underline-offset-4"
              onClick={(event) => onOptions(event.currentTarget)}
            >
              {t('home.publicSetup')}
            </Button>
          )}
          {pin && (
            <div className="flex flex-wrap items-center gap-x-3">
              <span
                data-selectable
                className="font-display text-[28px] font-bold text-ink tabular-nums"
              >
                {formatPin(pin)}
              </span>
              <CopyButton value={pin} />
            </div>
          )}
          {room?.share_path && (
            <div className="grid grid-cols-2 gap-2 pt-1">
              <CopyButton
                label={t('home.copyLink')}
                value={api.shareURL(room, status)}
                className="h-auto! min-h-11 whitespace-normal! rounded-xl! px-2! py-2"
                icon={<Link2 className="shrink-0" size={16} />}
              />
              <Button
                onClick={onQr}
                aria-haspopup="dialog"
                className="h-auto! min-h-11 whitespace-normal! rounded-xl! px-2! py-2"
                icon={<QrCode className="shrink-0" size={16} />}
              >
                {t('home.qr')}
              </Button>
            </div>
          )}
        </div>
      )}
      {actions && (
        <div className="mt-1 grid grid-cols-2 gap-2 md:mt-4 md:grid-cols-1 md:gap-2.5">
          {actions}
        </div>
      )}
    </section>
  );
}

interface OptionsProps extends Pick<InviteProps, 'status' | 'room' | 'ready'> {
  address: string;
  anchor: HTMLElement;
  requirePin: boolean;
  setRequirePin: (value: boolean) => void;
  publicInvite: boolean;
  onSetPublic: (value: boolean) => Promise<void>;
  funnelReady: boolean;
  onRefresh: () => Promise<void>;
  onClose: () => void;
  onInvite: () => void;
}

export function InviteOptions({
  anchor,
  status,
  room,
  address,
  ready,
  requirePin,
  setRequirePin,
  publicInvite,
  onSetPublic,
  funnelReady,
  onRefresh,
  onClose,
  onInvite,
}: OptionsProps) {
  const { t } = useHostI18n();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [code, setCode] = useState('');
  const [setup, setSetup] = useState<'waiting' | 'manual'>();
  const dnsReady = status?.capabilities?.magic_dns_enabled && status.capabilities.https_enabled;
  const funnel = !!status?.funnel_active;
  const automatic = !room && funnelReady && publicInvite && !funnel;
  const run = async (action: () => Promise<void>) => {
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await action();
    } catch (err) {
      setError(err instanceof Error && err.message ? err.message : t('home.tryAgain'));
    } finally {
      setBusy(false);
    }
  };
  const togglePin = async (next: boolean) => {
    if (room) await api.updateRoomSettings(room.id, { require_pin: next });
    setRequirePin(next);
    if (room) await onRefresh();
  };
  const openTailscale = (url: string) =>
    openExternalWithFallback(url, {
      hostname: window.location.hostname,
      openViaHost: api.openExternalURL,
      openWindow: (target) => window.open(target, '_blank', 'noopener,noreferrer'),
    });
  const openAdmin = () =>
    openTailscale(
      dnsReady
        ? 'https://login.tailscale.com/admin/acls/file'
        : 'https://login.tailscale.com/admin/dns',
    );
  const setUpPublic = async () => {
    const next = publicSetupStep(await api.setupTailnetFunnel().catch(() => null));
    if (next.open) await openTailscale(next.open);
    setSetup(next.state);
    if (next.refresh) await onRefresh();
  };
  const shareP2P = async () => {
    let host = await api.getTailcatStatus();
    if (!host.enabled || !host.address) host = await api.updateTailcat({ enabled: true });
    if (!host.address) throw new Error(t('home.tryAgain'));
    setCode(host.address);
    const hint = t(host.require_approval ? 'home.p2pApproval' : 'home.p2pPrivate');
    setNotice(hint);
    try {
      await navigator.clipboard.writeText(host.address);
      setNotice(`${t('common.copied')} ${hint}`);
    } catch {
      setError(t('host.clipboardDenied'));
    }
  };
  return (
    <Dialog title={t('home.options')} anchor={anchor} onClose={onClose}>
      {ready && address && (
        <div>
          <p className="font-semibold">{t('home.id')}</p>
          <div className="flex flex-wrap items-center gap-2">
            <span data-selectable className="min-w-0 flex-1 break-all tabular-nums">
              {address}
            </span>
            <CopyButton value={address} />
          </div>
          {status?.tailnet_ips?.[0] && status.tailnet_ips[0] !== address && (
            <p data-selectable className="text-ink-2 tabular-nums">
              {status.tailnet_ips[0]}
            </p>
          )}
        </div>
      )}
      <fieldset disabled={busy} className="space-y-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label className="flex min-h-11 cursor-pointer items-center gap-3 font-medium">
            <input
              className="size-5 accent-accent"
              type="checkbox"
              checked={room ? room.require_pin !== false : requirePin}
              onChange={(event) => void run(() => togglePin(event.target.checked))}
            />
            {t('home.requirePin')}
          </label>
          {room?.pin && room.require_pin !== false && (
            <div className="flex flex-wrap items-center gap-2">
              <span data-selectable className="font-semibold tabular-nums">
                {formatPin(room.pin)}
              </span>
              <CopyButton value={room.pin} />
            </div>
          )}
        </div>
        {status?.mode === 'tailnet' &&
          status.ready &&
          (funnel || funnelReady ? (
            <>
              <label className="flex min-h-11 cursor-pointer items-center gap-3 font-medium">
                <input
                  className="size-5 accent-accent"
                  type="checkbox"
                  checked={funnel || automatic}
                  onChange={(event) => void run(() => onSetPublic(event.target.checked))}
                />
                {t('home.public')}
              </label>
              <p className="text-ink-2">
                {t(funnel ? 'home.publicOn' : automatic ? 'home.publicAuto' : 'home.private')}
              </p>
            </>
          ) : (
            <div className="space-y-2">
              <p className="text-ink-2">{t('home.publicSetupHint')}</p>
              <Button
                variant="primary"
                icon={<Globe size={16} />}
                onClick={() => void run(setUpPublic)}
              >
                {t('home.publicSetup')}
              </Button>
              {setup === 'waiting' && <p role="status">{t('home.publicSetupWaiting')}</p>}
              {setup === 'manual' && (
                <>
                  <p className="text-warn-text">{t('home.publicSetupManual')}</p>
                  <p className="text-ink-2">
                    {t(dnsReady ? 'home.enableFunnel' : 'home.enableDns')}
                  </p>
                  <Button icon={<ExternalLink size={16} />} onClick={() => void run(openAdmin)}>
                    {t(dnsReady ? 'home.acls' : 'home.dns')}
                  </Button>
                </>
              )}
            </div>
          ))}
        {ready && (
          <div className="flex flex-wrap gap-2 pt-3">
            <Button icon={<Radio size={16} />} onClick={() => void run(shareP2P)}>
              {t('home.shareP2P')}
            </Button>
            <Button onClick={onInvite}>{t('home.inviteDevice')}</Button>
          </div>
        )}
      </fieldset>
      {busy && <p role="status">{t('common.loading')}</p>}
      {code && (
        <p data-selectable className="break-all text-ink-2">
          {code}
        </p>
      )}
      {notice && <p role="status">{notice}</p>}
      {error && (
        <p data-selectable role="alert" className="text-danger-text">
          {error}
        </p>
      )}
    </Dialog>
  );
}

export function QrInvite({
  room,
  status,
  onClose,
}: {
  room: Room;
  status: TailnetStatusResponse | null;
  onClose: () => void;
}) {
  const { t } = useHostI18n();
  const [ip, setIp] = useState(false);
  const ipUrl = api.shareIPURL(room, status);
  const link = (ip && ipUrl) || api.shareURL(room, status);
  const qr = useMemo(() => {
    try {
      return qrMatrixToSVG(generateQRMatrix(link));
    } catch {
      return null;
    }
  }, [link]);
  return (
    <Dialog title={t('share.qrTitle')} onClose={onClose}>
      <p className="text-ink-2">{t('share.qrHint')}</p>
      {qr ? (
        <svg
          role="img"
          aria-label={t('home.qr')}
          shapeRendering="crispEdges"
          className="mx-auto w-full max-w-64"
          viewBox={`0 0 ${qr.viewBoxSize} ${qr.viewBoxSize}`}
        >
          <rect width="100%" height="100%" fill="Canvas" style={{ colorScheme: 'light' }} />
          <path d={qr.path} className="fill-stage" />
        </svg>
      ) : (
        <p role="alert" data-selectable className="text-danger-text">
          {t('home.qrError')}
        </p>
      )}
      {ipUrl && (
        <label className="flex min-h-11 items-center gap-3">
          <input
            className="size-5 accent-accent"
            type="checkbox"
            checked={ip}
            onChange={(event) => setIp(event.target.checked)}
          />
          {t('share.ipLink')}
        </label>
      )}
      <p className="break-all text-ink-2" data-selectable>
        {link}
      </p>
      <div className="flex flex-wrap items-center justify-between gap-2">
        {room.require_pin !== false && room.pin && (
          <span data-selectable className="font-display text-2xl font-bold tabular-nums">
            {formatPin(room.pin)}
          </span>
        )}
        <CopyButton label={t('home.copyLink')} value={link} />
      </div>
    </Dialog>
  );
}
