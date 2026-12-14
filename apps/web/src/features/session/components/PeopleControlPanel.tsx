import type { MeetParticipant, Room, RoomStatsResponse } from '@tailassist/protocol';
import { Lock, LockOpen, Mic, MicOff, MousePointer2, UserX, Video, VideoOff } from 'lucide-react';
import { MacControlLimit } from '../../../components/capture/MacControlLimit';
import { Button } from '../../../components/ui/Button';
import { api, type LocalShareStatusResponse } from '../../../lib/api';
import { isMacControlRestricted, macControlLimit } from '../../../lib/hostServices';
import { t } from '../../../lib/i18n';
import { participantInitials } from '../../../lib/meet';
import type { MeetLocalState } from '../../../lib/webrtc';

export interface PeopleControlPanelProps {
  isHost: boolean;
  isDirectRemote: boolean;
  hostRoom: Room | null;
  roomMembers: MeetParticipant[];
  myActorId: string;
  activeSharerId: string;
  activeSharerName: string;
  activeSharerCanControl: boolean;
  activeSharerGrants: string[];
  myGrantedControllers: string[];
  isMeSharing: boolean;
  isSomeoneElseSharing: boolean;
  shareStarting: boolean;
  localDaemonStatus: LocalShareStatusResponse | null;
  localInputReady: boolean;
  inputBackend: string;
  inputHint: string;
  roomStats: RoomStatsResponse | null;
  requirePin: boolean;
  togglingPin: boolean;
  formattedPin: string;
  meetLocal: MeetLocalState;
  myCanBeControlled: boolean;
  canControl: boolean;
  busyId: string | null;
  controlReqSent: boolean;
  onStartShare: () => void;
  onStopShare: () => void;
  onToggleRequirePin: () => void;
  onToggleControl: (participantId: string, nextGrant: boolean) => void;
  onRequestControl: (targetId: string, targetName: string) => void;
  onRevoke: (participantId: string) => void;
}

/**
 * Inspector People & Remote Control panel: screen share summary, local HID
 * control engine diagnostics, join code toggle, and per-member control actions.
 */
export function PeopleControlPanel({
  isHost,
  isDirectRemote,
  hostRoom,
  roomMembers,
  myActorId,
  activeSharerId,
  activeSharerName,
  activeSharerCanControl,
  activeSharerGrants,
  myGrantedControllers,
  isMeSharing,
  isSomeoneElseSharing,
  shareStarting,
  localDaemonStatus,
  localInputReady,
  inputBackend,
  inputHint,
  roomStats,
  requirePin,
  togglingPin,
  formattedPin,
  meetLocal,
  myCanBeControlled,
  canControl,
  busyId,
  controlReqSent,
  onStartShare,
  onStopShare,
  onToggleRequirePin,
  onToggleControl,
  onRequestControl,
  onRevoke,
}: PeopleControlPanelProps) {
  const controlLimit = macControlLimit(inputBackend, localInputReady);
  // Remote unlock keeps full keyboard and mouse control on the lock screen.
  const fullControl = localInputReady && !isMacControlRestricted(controlLimit);
  return (
    <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-5 pb-5">
      {/* Screen Share & Control Status Summary */}
      <div className="space-y-2 text-sm">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="font-medium text-ink">
            {isMeSharing
              ? t('call.sharing')
              : isSomeoneElseSharing
                ? t('call.viewing', { name: activeSharerName })
                : t('call.noShare')}
          </span>
          <Button
            disabled={shareStarting}
            onClick={() => (isMeSharing ? onStopShare() : onStartShare())}
            variant="primary"
          >
            {t(shareStarting ? 'call.starting' : isMeSharing ? 'call.stopShare' : 'call.share')}
          </Button>
        </div>
      </div>

      {/* Local Computer's Remote Input Engine Status (Host A OR Desktop Member B) */}
      {(isHost || localDaemonStatus !== null) && (
        <div className="border-y border-line py-2.5 text-[13px]">
          <div className="flex flex-wrap items-center justify-between">
            <span className="font-medium text-ink">{t('call.localInput')}</span>
            <span
              className={`inline-flex items-center gap-1.5 tabular-nums text-[13px] ${
                fullControl ? 'text-live-text' : 'text-warn-text'
              }`}
            >
              <span className={`h-1.5 w-1.5 rounded-full ${fullControl ? 'bg-live' : 'bg-warn'}`} />
              {controlLimit ? (
                <MacControlLimit limit={controlLimit} />
              ) : localInputReady ? (
                t('host.ready')
              ) : (
                t('call.setup')
              )}
            </span>
          </div>
          <p className="mt-1 tabular-nums text-[13px] text-ink-3">
            {inputBackend || '—'}
            {isHost && roomStats?.injected_events
              ? ` · ${t('call.events')} ${roomStats.injected_events}`
              : ''}
          </p>
          {!fullControl && inputHint && (
            <div className="mt-1.5 space-y-1.5">
              <p data-selectable className="text-warn-text">
                {inputHint}
              </p>
              {!localInputReady && !controlLimit && (
                <Button
                  onClick={() => void api.openSystemSettings('accessibility').catch(() => {})}
                  variant="quiet"
                >
                  {t('host.openSettings')}
                </Button>
              )}
            </div>
          )}
          {isHost && roomStats?.last_input_error && (
            <p data-selectable className="mt-1 text-danger-text">
              {roomStats.last_input_error}
            </p>
          )}
        </div>
      )}

      {/* Host Meeting Join Code Setting (toggleable live inside the room) */}
      {isHost && hostRoom && !isDirectRemote && (
        <div className="space-y-2 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              {requirePin ? (
                <Lock className="size-4 text-live-text" />
              ) : (
                <LockOpen className="size-4 text-warn-text" />
              )}
              <span className="font-medium text-ink">{t('call.requireCode')}</span>
            </div>
            <Button
              role="switch"
              aria-label={t('call.requireCode')}
              aria-checked={requirePin}
              disabled={togglingPin}
              title={togglingPin ? t('common.loading') : undefined}
              onClick={onToggleRequirePin}
              variant={requirePin ? 'primary' : 'quiet'}
            >
              {t(requirePin ? 'common.on' : 'common.off')}
            </Button>
          </div>
          <p data-selectable className="text-sm tabular-nums text-ink-2">
            {t(requirePin ? 'call.pinOn' : 'call.pinOff', { code: formattedPin })}
          </p>
        </div>
      )}

      {roomMembers.length <= 1 ? (
        <p className="text-sm text-ink-3">{isHost ? t('call.waiting') : t('session.connected')}</p>
      ) : (
        <div className="space-y-2">
          {roomMembers.map((member) => {
            const isSelf = member.id === myActorId;
            const isMemberHost = member.id === 'p_host' || member.role === 'host';
            const isMemberSharing = activeSharerId === member.id;
            const hasControlOfMyScreen = isMeSharing && myGrantedControllers.includes(member.id);
            const isControllingActive =
              Boolean(activeSharerId) && activeSharerGrants.includes(member.id);
            const micOn = isSelf ? meetLocal.micOn : Boolean(member.mic_on);
            const camOn = isSelf ? meetLocal.camOn : Boolean(member.cam_on);

            return (
              <div key={member.id} className="space-y-2 border-t border-line pt-4 pb-2 text-sm">
                <div className="flex flex-wrap items-center justify-between gap-2.5">
                  <div className="flex min-w-0 items-center gap-2.5">
                    <div className="relative flex size-10 shrink-0 items-center justify-center rounded-full bg-accent-soft font-semibold text-accent-text">
                      {participantInitials(member.display_name)}
                      <span
                        className={`absolute -right-0.5 -bottom-0.5 h-2.5 w-2.5 rounded-full border-2 border-rail ${
                          isMemberSharing
                            ? 'bg-accent'
                            : isControllingActive
                              ? 'bg-warn'
                              : 'bg-live'
                        }`}
                      />
                    </div>
                    <div className="min-w-0">
                      <div className="flex items-center gap-1.5">
                        <span
                          title={member.display_name}
                          className="truncate font-semibold text-ink"
                        >
                          {member.display_name}
                        </span>
                        {isSelf && (
                          <span className="shrink-0 text-[13px] font-normal text-ink-3">
                            ({t('call.you')})
                          </span>
                        )}
                        {isMemberHost && (
                          <span className="shrink-0 rounded-full border border-accent-border bg-accent-soft px-1.5 py-0.2 text-[13px] font-semibold text-accent-text">
                            {t('call.host')}
                          </span>
                        )}
                      </div>
                      <div className="mt-0.5 flex items-center gap-2 text-[13px] text-ink-3">
                        <span className="inline-flex items-center gap-1">
                          {isMemberSharing
                            ? t('call.presenting')
                            : isControllingActive
                              ? t('call.controllingScreen')
                              : t('call.inCall')}
                        </span>
                        <span aria-hidden="true">·</span>
                        <span
                          title={`${t('meet.mic')} · ${t(micOn ? 'common.on' : 'common.off')}`}
                          className={micOn ? 'text-live-text' : 'text-ink-3'}
                        >
                          {micOn ? <Mic className="size-4" /> : <MicOff className="size-4" />}
                        </span>
                        <span
                          title={`${t('meet.cam')} · ${t(camOn ? 'common.on' : 'common.off')}`}
                          className={camOn ? 'text-live-text' : 'text-ink-3'}
                        >
                          {camOn ? <Video className="size-4" /> : <VideoOff className="size-4" />}
                        </span>
                      </div>
                    </div>
                  </div>
                </div>

                {!isSelf && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    {isMeSharing && myCanBeControlled && (
                      <Button
                        disabled={busyId === member.id}
                        title={busyId === member.id ? t('common.loading') : undefined}
                        onClick={() => onToggleControl(member.id, !hasControlOfMyScreen)}
                        variant={hasControlOfMyScreen ? 'primary' : 'quiet'}
                      >
                        <MousePointer2 className="size-4" />
                        {t(hasControlOfMyScreen ? 'call.stopControl' : 'call.allow')}
                      </Button>
                    )}

                    {isMemberSharing && activeSharerCanControl && !canControl && (
                      <Button
                        disabled={controlReqSent}
                        title={controlReqSent ? t('call.requested') : undefined}
                        onClick={() => onRequestControl(member.id, member.display_name)}
                        variant="primary"
                      >
                        <MousePointer2 className="size-4" />
                        {t(controlReqSent ? 'call.requested' : 'call.request')}
                      </Button>
                    )}

                    {isHost && !isMemberHost && (
                      <Button
                        disabled={busyId === member.id}
                        title={busyId === member.id ? t('common.loading') : undefined}
                        onClick={() => onRevoke(member.id)}
                        variant="ghost"
                      >
                        <UserX className="size-4" />
                        {t('call.remove')}
                      </Button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
