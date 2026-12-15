import type {
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { LogIn, Video, Wrench, X } from 'lucide-react';
import { type ReactNode, useState } from 'react';
import { Dialog } from '../../components/home/Dialog';
import { NetworkToolsPanel } from '../../components/network/NetworkToolsPanel';
import { computeSetupChecklist } from '../../components/onboarding/setupChecklist';
import { AppShell, type Page } from '../../components/shell/AppShell';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { getApiBasePath } from '../../lib/remoteTarget';
import type { SavedTailcatHost } from '../../lib/savedTailcat';
import { ComputerGallery } from './ComputerGallery';
import { DeviceInvites } from './DeviceInvites';
import { Invite, InviteOptions, QrInvite, usePreference } from './Invite';
import { canShowMacUnlock, MacUnlockAction } from './MacUnlockAction';
import { Meetings } from './Meetings';
import { ThisComputer } from './ThisComputer';
import './home.css';

export interface HomeViewProps {
  health: HealthResponse | null;
  tailnetStatus: TailnetStatusResponse | null;
  peers: TailnetPeer[];
  savedTailcatHosts?: SavedTailcatHost[];
  rooms: Room[];
  error: string | null;
  onRefresh: () => Promise<void>;
  onOpenSession: (roomId: string, autoShare?: boolean) => void;
  onOpenJoinModal: () => void;
  onConnectPeer: (peer: TailnetPeer) => Promise<void>;
  /** Resolves with a short notice when the session opened somewhere other than this window. */
  onDirectRemotePeer?: (peer: TailnetPeer) => Promise<string | undefined>;
  onConnectTailcat?: (
    address: string,
    opts?: { pin?: string; roomId?: string; token?: string; label?: string },
  ) => Promise<void>;
  onRemoveSavedTailcat?: (address: string) => void;
  page: Page;
  activeRoom?: Room;
  onNavigate: (page: Page) => void;
  pendingTotal: number;
  requests: ReactNode;
  settings: ReactNode;
  children: ReactNode;
}

type Panel = 'host' | 'network' | 'qr' | 'device' | { options: HTMLElement };

export function HomeView(props: HomeViewProps) {
  const {
    health,
    tailnetStatus: status,
    rooms,
    activeRoom,
    page,
    error,
    onRefresh,
    onOpenJoinModal,
    onOpenSession,
  } = props;
  const { t } = useHostI18n();
  const [panel, setPanel] = useState<Panel>();
  const [starting, setStarting] = useState(false);
  const [problem, setProblem] = useState('');
  const [requirePin, setRequirePin] = usePreference('tailassist.require_pin');
  const [publicInvite, setPublicInvite] = usePreference('tailassist.public_invite');
  const ready = !error && health?.status === 'ok';
  const hostName = status?.hostname || health?.hostname || '';
  const address = status?.magic_dns_name || status?.tailnet_ips?.[0] || hostName;
  const hostDisplayName =
    status?.self_display_name?.trim() ||
    status?.self_login?.split('@')[0]?.trim() ||
    hostName ||
    t('home.brand');
  const room =
    activeRoom && !activeRoom.direct_remote && !activeRoom.closed
      ? activeRoom
      : rooms.find((item) => !item.direct_remote && !item.closed);
  const funnelReady = Boolean(
    status?.mode === 'tailnet' &&
      status.ready &&
      status.capabilities?.magic_dns_enabled &&
      status.capabilities.https_enabled &&
      status.capabilities.funnel_capable,
  );
  const setup = computeSetupChecklist(health, status);
  const close = () => setPanel(undefined);
  const openHost = () => {
    setPanel('host');
  };
  const updatePublicInvite = async (enabled: boolean) => {
    // Switching off the future meeting default needs no network change.
    if (enabled || status?.funnel_active) {
      await api.setTailnetFunnel({ enabled, room_id: enabled ? room?.id : undefined });
    }
    setPublicInvite(enabled);
    await onRefresh();
  };
  const start = async () => {
    if (starting || !ready) return;
    setStarting(true);
    setProblem('');
    try {
      let funnel = !!status?.funnel_active;
      if (!funnel && funnelReady && publicInvite) {
        try {
          funnel = (await api.setTailnetFunnel({ enabled: true })).funnel_active;
        } catch {
          // A private meeting can still start when the public link is unavailable.
        }
      }
      const created = await api.createRoom({
        title: t('home.meetingTitle', { name: hostDisplayName }),
        mode: funnel ? 'guest_funnel' : 'private_tailnet',
        require_pin: requirePin,
        host_display_name: hostDisplayName,
      });
      await onRefresh();
      onOpenSession(created.room.id, false);
    } catch (err) {
      setProblem(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setStarting(false);
    }
  };
  const actions = (
    <>
      <Button
        className="h-auto! min-h-11 whitespace-normal! rounded-xl! px-3! py-2 md:text-[15px]!"
        variant="primary"
        icon={<Video className="shrink-0" size={18} />}
        disabled={!ready || starting}
        onClick={() => void start()}
      >
        {t(starting ? 'home.starting' : 'home.start')}
      </Button>
      <Button
        className="h-auto! min-h-11 whitespace-normal! rounded-xl! bg-surface! px-3! py-2 hover:bg-surface-active! md:text-[15px]!"
        icon={<LogIn className="shrink-0" size={18} />}
        onClick={onOpenJoinModal}
        aria-haspopup="dialog"
      >
        {t('home.joinCode')}
      </Button>
    </>
  );
  const missing = setup.steps
    .filter((step) => !step.done && !step.optional)
    .map((step) =>
      t(
        step.id === 'screen'
          ? 'home.screen'
          : step.id === 'control'
            ? 'home.control'
            : 'home.signIn',
      ),
    );
  const invite = (
    <Invite
      room={room}
      status={status}
      ready={ready}
      actions={page === 'meetings' ? null : actions}
      publicDefault={Boolean(status?.funnel_active || (publicInvite && funnelReady))}
      requirePin={requirePin}
      onOptions={(options) => setPanel({ options })}
      onQr={() => setPanel('qr')}
    />
  );
  return (
    <AppShell
      page={page}
      onNavigate={props.onNavigate}
      onComputer={openHost}
      onNetwork={ready ? () => setPanel('network') : undefined}
      setupReady={setup.allRequiredReady}
      error={error}
      onResume={activeRoom && ready ? () => onOpenSession(activeRoom.id, false) : undefined}
      pendingTotal={props.pendingTotal}
      remote={activeRoom?.direct_remote}
      health={health}
      tailnetStatus={status}
      invite={invite}
    >
      {props.requests}
      {(error || problem) && (
        <div
          role="alert"
          className="flex flex-wrap items-center gap-3 bg-danger-soft px-5 py-3 text-sm text-danger-text"
        >
          <p data-selectable className="min-w-0 flex-1 basis-60 break-words">
            {problem || error}
          </p>
          {error && <Button onClick={() => void onRefresh()}>{t('common.retry')}</Button>}

          {problem && (
            <Button
              iconOnly
              variant="ghost"
              aria-label={t('common.close')}
              onClick={() => setProblem('')}
            >
              <X size={16} />
            </Button>
          )}
        </div>
      )}
      {page === 'settings' ? (
        <div className="ta-settings">{props.settings}</div>
      ) : (
        <div className="mx-auto w-full max-w-[1496px] space-y-4 px-4 py-4 md:space-y-6 md:px-6 md:py-7 xl:px-8">
          {ready && !setup.allRequiredReady && (
            <div className="flex flex-wrap items-center gap-3 rounded-2xl bg-warn-soft px-4 py-3 text-warn-text">
              <Wrench size={19} aria-hidden />
              <div className="min-w-0 flex-1 basis-44 text-sm">
                <p className="font-semibold">{t('home.setup')}</p>
                <p>{missing.join(' · ')}</p>
              </div>
              <Button className="rounded-xl!" onClick={openHost} aria-haspopup="dialog">
                {t('home.thisComputer')}
              </Button>
            </div>
          )}
          {page === 'home' ? (
            <>
              <div className="md:hidden">{invite}</div>
              <ComputerGallery
                {...props}
                onInvite={() => setPanel('device')}
                tools={
                  ready &&
                  canShowMacUnlock(health.host_os, window.location.hostname, getApiBasePath()) && (
                    <MacUnlockAction
                      busy={health.active_rooms > 0 || rooms.some((item) => !item.closed)}
                    />
                  )
                }
              />
            </>
          ) : (
            <Meetings
              {...props}
              actions={actions}
              mobileInvite={room ? null : invite}
              inviteRoomId={room?.id}
              onOptions={(options) => setPanel({ options })}
              onQr={() => setPanel('qr')}
            />
          )}
        </div>
      )}
      {typeof panel === 'object' && (
        <InviteOptions
          anchor={panel.options}
          room={room}
          status={status}
          address={address}
          ready={ready}
          requirePin={requirePin}
          setRequirePin={setRequirePin}
          publicInvite={publicInvite}
          onSetPublic={updatePublicInvite}
          funnelReady={funnelReady}
          onRefresh={onRefresh}
          onClose={close}
          onInvite={() => setPanel('device')}
        />
      )}
      {panel === 'qr' && room && <QrInvite room={room} status={status} onClose={close} />}
      {panel === 'device' && <DeviceInvites onClose={close} />}
      {panel === 'network' && (
        <Dialog wide title={t('host.networkTools')} onClose={close}>
          <NetworkToolsPanel showTitle={false} onConnectTailcat={props.onConnectTailcat} />
        </Dialog>
      )}
      {panel === 'host' && (
        <ThisComputer
          {...props}
          setup={setup}
          address={address}
          onClose={close}
          onSetPublic={updatePublicInvite}
        />
      )}
      {props.children}
    </AppShell>
  );
}
