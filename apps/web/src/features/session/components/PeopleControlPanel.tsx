import type { MeetParticipant, Room, RoomStatsResponse } from '@tailassist/protocol';
import { Lock, LockOpen, Mic, MicOff, MousePointer2, UserX, Video, VideoOff } from 'lucide-react';
import { MacControlLimit } from '../../../components/capture/MacControlLimit';
import { defaultActorColor } from '../../../lib/annotations';
import { api, type LocalShareStatusResponse } from '../../../lib/api';
import { isMacControlRestricted, macControlLimit } from '../../../lib/hostServices';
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
    <div className="flex-1 space-y-4 overflow-y-auto p-3.5">
      <div className="flex items-center justify-between">
        <h3 className="text-xs font-semibold text-ink">People &amp; Remote Control</h3>
        <span className="font-mono text-[11px] text-ink-3">
          {roomMembers.length} {roomMembers.length === 1 ? 'member' : 'members'}
        </span>
      </div>

      {/* Screen Share & Control Status Summary */}
      <div className="space-y-2 rounded-lg border border-line bg-inset p-2.5 text-[11.5px]">
        <div className="flex items-center justify-between gap-2">
          <span className="font-medium text-ink">
            {isMeSharing
              ? 'You are sharing your screen'
              : isSomeoneElseSharing
                ? `${activeSharerName} is sharing`
                : 'No screen shared'}
          </span>
          <button
            type="button"
            disabled={shareStarting}
            onClick={() => (isMeSharing ? onStopShare() : onStartShare())}
            className={`inline-flex h-6 items-center gap-1 rounded px-2 text-[11px] font-medium transition disabled:opacity-50 ${
              isMeSharing
                ? 'bg-danger-soft text-danger-text hover:bg-danger/20'
                : 'bg-accent text-accent-ink hover:bg-accent-hover'
            }`}
          >
            {isMeSharing ? 'Stop Share' : 'Share Screen'}
          </button>
        </div>
        <p className="text-[11px] leading-relaxed text-ink-3">
          {isMeSharing
            ? 'Grant or revoke control below, or click Stop Share anytime.'
            : 'Any member can share their screen and allow remote control in either direction without rejoining.'}
        </p>
      </div>

      {/* Local Computer's Remote Input Engine Status (Host A OR Desktop Member B) */}
      {(isHost || localDaemonStatus !== null) && (
        <div className="border-y border-line py-2.5 text-[11.5px]">
          <div className="flex items-center justify-between">
            <span className="font-medium text-ink">This Computer’s Control Engine</span>
            <span
              className={`inline-flex items-center gap-1.5 font-mono text-[10.5px] ${
                fullControl ? 'text-live-text' : 'text-warn-text'
              }`}
            >
              <span className={`h-1.5 w-1.5 rounded-full ${fullControl ? 'bg-live' : 'bg-warn'}`} />
              {controlLimit ? (
                <MacControlLimit limit={controlLimit} />
              ) : localInputReady ? (
                'Ready'
              ) : (
                'Setup Needed'
              )}
            </span>
          </div>
          <p className="mt-1 font-mono text-[10.5px] text-ink-3">
            {inputBackend || 'native'}
            {isHost && roomStats?.injected_events ? ` · ${roomStats.injected_events} events` : ''}
          </p>
          {!fullControl && inputHint && (
            <div className="mt-1.5 space-y-1.5">
              <p className="text-warn-text">{inputHint}</p>
              {!localInputReady && !controlLimit && (
                <button
                  type="button"
                  onClick={() => void api.openSystemSettings('accessibility').catch(() => {})}
                  className="inline-flex h-6 items-center gap-1 rounded border border-warn/40 bg-warn-soft px-2 text-[10.5px] font-medium text-warn-text transition hover:bg-warn/25"
                >
                  Open Accessibility Settings
                </button>
              )}
            </div>
          )}
          {isHost && roomStats?.last_input_error && (
            <p className="mt-1 text-danger-text">Last error: {roomStats.last_input_error}</p>
          )}
        </div>
      )}

      {/* Host Meeting Join Code Setting (toggleable live inside the room) */}
      {isHost && hostRoom && !isDirectRemote && (
        <div className="space-y-2 rounded-lg border border-line bg-inset p-2.5 text-[11.5px]">
          <div className="flex items-center justify-between gap-2">
            <div className="flex items-center gap-1.5">
              {requirePin ? (
                <Lock className="h-3.5 w-3.5 text-live-text" />
              ) : (
                <LockOpen className="h-3.5 w-3.5 text-warn-text" />
              )}
              <span className="font-medium text-ink">Require Join Code</span>
            </div>
            <button
              type="button"
              role="switch"
              aria-checked={requirePin}
              disabled={togglingPin}
              onClick={onToggleRequirePin}
              className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition disabled:opacity-50 ${
                requirePin ? 'border-accent bg-accent' : 'border-line-strong bg-surface-active'
              }`}
            >
              <span
                className={`inline-block h-3.5 w-3.5 rounded-full bg-white shadow transition-transform ${
                  requirePin ? 'translate-x-4' : 'translate-x-0.5'
                }`}
              />
            </button>
          </div>
          <p className="text-[10.5px] leading-relaxed text-ink-3">
            {requirePin
              ? `Guests must enter code ${formattedPin} (or use your invite link) before waiting for your approval.`
              : 'Join code is off — anyone with your invite link can knock without typing a 6-digit code.'}
          </p>
        </div>
      )}

      {roomMembers.length <= 1 ? (
        <p className="text-xs text-ink-3">
          {isHost
            ? 'Copy the invite link or QR code above to bring others into this meeting.'
            : 'Connected to the meeting.'}
        </p>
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
            const avatarColor = defaultActorColor(member.id);

            return (
              <div
                key={member.id}
                className="space-y-2.5 rounded-lg border border-line bg-surface/65 p-2.5 text-xs transition hover:border-line-strong"
              >
                <div className="flex items-center justify-between gap-2.5">
                  <div className="flex min-w-0 items-center gap-2.5">
                    <div
                      className="relative flex h-8 w-8 shrink-0 items-center justify-center rounded-full border text-[11px] font-semibold tracking-tight text-white"
                      style={{
                        backgroundColor: `${avatarColor}28`,
                        borderColor: `${avatarColor}88`,
                        color: avatarColor,
                      }}
                    >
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
                        <span className="truncate font-semibold text-ink">
                          {member.display_name}
                        </span>
                        {isSelf && (
                          <span className="shrink-0 text-[10.5px] font-normal text-ink-3">
                            (You)
                          </span>
                        )}
                        {isMemberHost && (
                          <span className="shrink-0 rounded-full border border-accent-border bg-accent-soft px-1.5 py-0.2 text-[9.5px] font-semibold text-accent-text">
                            Host
                          </span>
                        )}
                      </div>
                      <div className="mt-0.5 flex items-center gap-2 text-[10.5px] text-ink-3">
                        <span className="inline-flex items-center gap-1">
                          {isMemberSharing
                            ? 'Sharing screen'
                            : isControllingActive
                              ? 'Controlling screen'
                              : 'In Call'}
                        </span>
                        <span aria-hidden="true">·</span>
                        <span
                          title={micOn ? 'Microphone on' : 'Microphone muted'}
                          className={micOn ? 'text-live-text' : 'text-ink-3'}
                        >
                          {micOn ? <Mic className="h-3 w-3" /> : <MicOff className="h-3 w-3" />}
                        </span>
                        <span
                          title={camOn ? 'Camera on' : 'Camera off'}
                          className={camOn ? 'text-live-text' : 'text-ink-3'}
                        >
                          {camOn ? <Video className="h-3 w-3" /> : <VideoOff className="h-3 w-3" />}
                        </span>
                      </div>
                    </div>
                  </div>
                </div>

                {!isSelf && (
                  <div className="flex flex-wrap items-center gap-1.5 border-t border-line/70 pt-2">
                    {isMeSharing && myCanBeControlled && (
                      <button
                        type="button"
                        disabled={busyId === member.id}
                        onClick={() => onToggleControl(member.id, !hasControlOfMyScreen)}
                        className={`inline-flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md border px-2 text-[11px] font-medium transition ${
                          hasControlOfMyScreen
                            ? 'border-warn/40 bg-warn-soft text-warn-text hover:brightness-105'
                            : 'ta-control-shadow border-line-strong bg-canvas text-ink hover:bg-surface-hover'
                        }`}
                      >
                        <MousePointer2 className="h-3 w-3" />
                        {hasControlOfMyScreen ? 'Stop Control' : 'Allow Control'}
                      </button>
                    )}

                    {isMemberSharing && activeSharerCanControl && !canControl && (
                      <button
                        type="button"
                        disabled={controlReqSent}
                        onClick={() => onRequestControl(member.id, member.display_name)}
                        className="ta-primary-shadow inline-flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md bg-accent px-2 text-[11px] font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-60"
                      >
                        <MousePointer2 className="h-3 w-3" />
                        {controlReqSent ? 'Requested…' : 'Request Control'}
                      </button>
                    )}

                    {isHost && !isMemberHost && (
                      <button
                        type="button"
                        disabled={busyId === member.id}
                        onClick={() => onRevoke(member.id)}
                        className="inline-flex h-7 items-center gap-1 rounded-md border border-danger/25 bg-danger-soft/50 px-2.5 text-[11px] font-medium text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
                      >
                        <UserX className="h-3 w-3" />
                        Remove
                      </button>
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
