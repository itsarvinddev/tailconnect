import type { Room, TailnetStatusResponse } from '@tailassist/protocol';
import { ExternalLink, Link2, QrCode, Radio, SlidersHorizontal } from 'lucide-react';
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
      } catch {
        /* Use the in-memory preference. */
      }
    },
  ] as const;
}

interface InviteProps {
  room?: Room;
  status: TailnetStatusResponse | null;
  address: string;
  actions: ReactNode;
  ready: boolean;
  onOptions: (anchor: HTMLElement) => void;
  onQr: () => void;
}
export function Invite({ room, status, address, actions, ready, onOptions, onQr }: InviteProps) {
  const { t } = useHostI18n();
  const pin = room?.require_pin !== false && room?.pin;
  return (
    <section className="rounded-card bg-surface p-4 shadow-card md:bg-transparent md:p-0 md:shadow-none">
      <div className="flex items-center justify-between gap-2 md:pl-2">
        <h2 className="text-lg font-semibold md:text-xl">{t('home.invite')}</h2>
        <Button
          variant="ghost"
          iconOnly
          aria-label={t('home.options')}
          title={t('home.options')}
          aria-haspopup="dialog"
          onClick={(event) => onOptions(event.currentTarget)}
        >
          <SlidersHorizontal size={18} />
        </Button>
      </div>
      {ready && (
        <>
          {pin ? (
            <p
              data-selectable
              className="break-all font-display text-[42px] font-bold leading-[1.2] text-accent-text tabular-nums md:mt-1 md:pl-2 md:text-[52px]"
            >
              {formatPin(pin)}
            </p>
          ) : room ? (
            <p className="py-2 text-ink-2 md:pl-2">{t('home.noPin')}</p>
          ) : (
            <div className="mt-1 md:pl-2">
              <div className="flex flex-wrap items-center gap-1">
                <p
                  data-selectable
                  title={address}
                  className="min-w-0 flex-1 truncate font-display text-xl font-bold text-accent-text tabular-nums"
                >
                  {address}
                </p>
                <CopyButton value={address} />
              </div>
              <p className="mt-1 text-sm text-ink-2">{t('home.startForLink')}</p>
            </div>
          )}
          {room?.share_path && (
            <div className="mt-3 grid grid-cols-2 gap-2 md:mt-5">
              <CopyButton
                label={t('home.copyLink')}
                value={api.shareURL(room, status)}
                className="h-auto! min-h-11 whitespace-normal! px-2! py-2"
                icon={<Link2 className="shrink-0" size={18} />}
              />
              <Button
                onClick={onQr}
                aria-haspopup="dialog"
                className="h-auto! min-h-11 whitespace-normal! px-2! py-2"
                icon={<QrCode className="shrink-0" size={18} />}
              >
                {t('home.qr')}
              </Button>
            </div>
          )}
        </>
      )}
      <div className="mt-4 grid grid-cols-2 gap-2 md:mt-7 md:grid-cols-1 md:gap-3">{actions}</div>
    </section>
  );
}

interface OptionsProps extends Pick<InviteProps, 'status' | 'room' | 'address' | 'ready'> {
  anchor: HTMLElement;
  requirePin: boolean;
  setRequirePin: (value: boolean) => void;
  publicInvite: boolean;
  setPublicInvite: (value: boolean) => void;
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
  setPublicInvite,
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
  const togglePublic = async (next: boolean) => {
    if (!automatic)
      await api.setTailnetFunnel({ enabled: next, room_id: next ? room?.id : undefined });
    setPublicInvite(next);
    await onRefresh();
  };
  const openAdmin = () =>
    openExternalWithFallback(
      dnsReady
        ? 'https://login.tailscale.com/admin/acls/file'
        : 'https://login.tailscale.com/admin/dns',
      {
        hostname: window.location.hostname,
        openViaHost: api.openExternalURL,
        openWindow: (url) => window.open(url, '_blank', 'noopener,noreferrer'),
      },
    );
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
      {ready && (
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
                  onChange={(event) => void run(() => togglePublic(event.target.checked))}
                />
                {t('home.public')}
              </label>
              <p className="text-ink-2">
                {t(funnel ? 'home.publicOn' : automatic ? 'home.publicAuto' : 'home.private')}
              </p>
            </>
          ) : (
            <div className="space-y-2">
              <p className="text-ink-2">{t(dnsReady ? 'home.enableFunnel' : 'home.enableDns')}</p>
              <Button icon={<ExternalLink size={16} />} onClick={() => void run(openAdmin)}>
                {t(dnsReady ? 'home.acls' : 'home.dns')}
              </Button>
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
