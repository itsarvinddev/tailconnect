import type {
  HealthResponse,
  Room,
  TailnetPeer,
  TailnetStatusResponse,
} from '@tailassist/protocol';
import { Network, Wrench, X } from 'lucide-react';
import { type ReactNode, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { NetworkToolsPanel } from '../../components/network/NetworkToolsPanel';
import { SetupChecklistCard } from '../../components/onboarding/SetupChecklistCard';
import { computeSetupChecklist } from '../../components/onboarding/setupChecklist';
import { AppShell, type Page } from '../../components/shell/AppShell';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { macControlLimit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';
import { getApiBasePath } from '../../lib/remoteTarget';
import type { SavedTailcatHost } from '../../lib/savedTailcat';
import { ComputerGallery } from './ComputerGallery';
import { DeviceInvites } from './DeviceInvites';
import { Invite, InviteOptions, QrInvite, usePreference } from './Invite';
import { canShowMacUnlock, MacUnlockAction } from './MacUnlockAction';
import { Meetings } from './Meetings';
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
  const [opening, setOpening] = useState(false);
  const [hostError, setHostError] = useState('');
  const [requirePin, setRequirePin] = usePreference('tailassist.require_pin');
  const [publicInvite, setPublicInvite] = usePreference('tailassist.public_invite');
  const ready = health?.status === 'ok';
  const hostName = status?.hostname || health?.hostname || '';
  const address = status?.magic_dns_name || status?.tailnet_ips?.[0] || hostName || '127.0.0.1';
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
    setHostError('');
    setPanel('host');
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
  const openInput = async () => {
    setOpening(true);
    setHostError('');
    try {
      await api.openSystemSettings('accessibility');
      window.setTimeout(() => void onRefresh(), 2000);
    } catch (err) {
      setHostError(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setOpening(false);
    }
  };
  const actions = (meetings = false) => {
    const join = (
      <Button
        size="lg"
        className="h-auto! min-h-12 whitespace-normal! px-3! py-2 md:text-base!"
        variant={meetings ? 'quiet' : 'primary'}
        onClick={onOpenJoinModal}
      >
        {t('home.joinCode')}
      </Button>
    );
    const create = (
      <Button
        size="lg"
        className="h-auto! min-h-12 whitespace-normal! px-3! py-2 md:text-base!"
        variant={meetings ? 'primary' : 'quiet'}
        disabled={!ready || starting}
        onClick={() => void start()}
      >
        {t(starting ? 'home.starting' : 'home.start')}
      </Button>
    );
    return meetings ? (
      <>
        {create}
        {join}
      </>
    ) : (
      <>
        {join}
        {create}
      </>
    );
  };
  const invite = (
    <Invite
      room={room}
      status={status}
      address={address}
      ready={ready}
      actions={actions()}
      onOptions={(options) => setPanel({ options })}
      onQr={() => setPanel('qr')}
    />
  );
  const tools = ready && (
    <>
      <Button variant="ghost" icon={<Network size={16} />} onClick={() => setPanel('network')}>
        {t('host.networkTools')}
      </Button>
      {canShowMacUnlock(health.host_os, window.location.hostname, getApiBasePath()) && (
        <MacUnlockAction busy={health.active_rooms > 0 || rooms.some((item) => !item.closed)} />
      )}
    </>
  );
  return (
    <AppShell
      page={page}
      onNavigate={props.onNavigate}
      onComputer={openHost}
      onResume={activeRoom ? () => onOpenSession(activeRoom.id, false) : undefined}
      pendingTotal={props.pendingTotal}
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
          {!ready && <Button onClick={onOpenJoinModal}>{t('home.joinCode')}</Button>}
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
        <div className="mx-auto w-full max-w-[608px] space-y-5 px-4 py-4 md:px-6 md:py-6 min-[1100px]:max-w-[1048px] min-[1540px]:max-w-[1768px] min-[1960px]:max-w-[2348px]">
          {page === 'home' ? (
            <>
              <div className="md:hidden">{invite}</div>
              {ready && !setup.allRequiredReady && (
                <div className="flex flex-wrap items-center gap-3 rounded-card bg-warn-soft p-3 text-warn-text">
                  <span className="flex-1 px-2">{t('home.setup')}</span>
                  <Button icon={<Wrench size={16} />} onClick={openHost}>
                    {t('home.thisComputer')}
                  </Button>
                </div>
              )}
              <ComputerGallery {...props} onInvite={() => setPanel('device')} tools={tools} />
            </>
          ) : (
            <Meetings {...props} actions={actions(true)} />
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
          setPublicInvite={setPublicInvite}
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
          <div className="ta-network">
            <NetworkToolsPanel onConnectTailcat={props.onConnectTailcat} />
          </div>
        </Dialog>
      )}
      {panel === 'host' && (
        <Dialog wide title={t('home.thisComputer')} onClose={close}>
          {ready && (
            <>
              <div className="flex flex-wrap items-center gap-2">
                <p data-selectable className="min-w-0 flex-1 break-all tabular-nums">
                  {address}
                </p>
                <CopyButton value={address} />
              </div>
              <p data-selectable className="text-ink-2 tabular-nums">
                {[
                  health.host_os,
                  health.version,
                  status?.tailnet_ips?.join(' · '),
                  status?.mode,
                  status?.funnel_active ? 'Funnel' : 'P2P',
                ]
                  .filter(Boolean)
                  .join(' · ')}
              </p>
              <SetupChecklistCard
                health={health}
                tailnetStatus={status}
                onRefresh={onRefresh}
                onError={setHostError}
              />
              {(!health.input_ready ||
                macControlLimit(health.input_backend, health.input_ready)) && (
                <div className="space-y-2">
                  <p data-selectable className="text-warn-text">
                    {health.input_hint}
                  </p>
                  {!macControlLimit(health.input_backend, health.input_ready) && (
                    <Button disabled={opening} onClick={() => void openInput()}>
                      {t(opening ? 'common.loading' : 'host.openSettings')}
                    </Button>
                  )}
                </div>
              )}
              <p>
                {t('shortcuts.panicCut')} · <kbd>Ctrl + Alt + Shift + ⌫</kbd>
              </p>
            </>
          )}
          {(hostError || error) && (
            <p role="alert" data-selectable className="text-danger-text">
              {hostError || error}
            </p>
          )}
          <Button
            onClick={() => {
              close();
              props.onNavigate('settings');
            }}
          >
            {t('home.settings')}
          </Button>
        </Dialog>
      )}
      {props.children}
    </AppShell>
  );
}
