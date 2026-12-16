import {
  Camera,
  CircleDot,
  Crosshair,
  Ellipsis,
  Expand,
  EyeOff,
  Focus,
  Folder,
  KeyRound,
  LayoutGrid,
  type LucideIcon,
  Maximize2,
  MessageSquare,
  Mic,
  MicOff,
  Minimize2,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  PenTool,
  PhoneOff,
  RotateCcw,
  Scaling,
  Square,
  Trash2,
  Undo2,
  Users,
  Video,
  VideoOff,
  Volume2,
  VolumeX,
} from 'lucide-react';
import { type ReactNode, useEffect, useState } from 'react';
import { Button } from '../../../components/ui/Button';
import type { AnnotationTool } from '../../../lib/annotations';
import type { I18n } from '../../../lib/i18n';
import type { StageViewMode } from '../../../lib/meetLayout';
import { isSessionRecordingSupported } from '../../../lib/recorder';
import type { MeetLocalState } from '../../../lib/webrtc';
import type { DrawerTab } from '../sessionHelpers';
import { SessionPanel } from './SessionPanel';

export interface FloatingControlDockProps {
  pinned?: boolean;
  isHost: boolean;
  meetLocal: MeetLocalState;
  shareStarting: boolean;
  isMeSharing: boolean;
  isSomeoneElseSharing: boolean;
  activeSharerId: string;
  otherMembersCount: number;
  myCanBeControlled: boolean;
  anyControlGranted: boolean;
  audioMuted: boolean;
  annotationTool: AnnotationTool;
  hasAnnotationContent: boolean;
  annotationColor: string;
  fitMode: 'fit' | 'native';
  stageView: StageViewMode;
  isRecording: boolean;
  drawer: DrawerTab;
  onOpen: (tab: DrawerTab) => void;
  moreActions: ReactNode;
  isDirectRemote: boolean;
  activityBadge: number;
  peopleBadge: number;
  filesBadge: number;
  qualityOverride: string;
  canSetQuality?: boolean;
  qualityTarget?: string;
  /** Shows "Match my screen" (the host still authorizes every request). */
  displayMatchAvailable?: boolean;
  displayMatchBusy?: boolean;
  displayMatchRestorable?: boolean;
  /** Shows Ctrl+Alt+Del (Windows host with its remote unlock service ready). */
  secureAttentionAvailable?: boolean;
  canLeaveViewer: boolean;
  privacyScreenSupported: boolean;
  privacyScreenEnabled: boolean;
  privacyScreenBusy: boolean;
  privacyScreenHint?: string;
  t: I18n['t'];
  onToggleMic: () => void;
  onToggleCam: () => void;
  onToggleShare: () => void;
  onToggleControlAction: () => void;
  onToggleAudioMuted: () => void;
  onTogglePrivacyScreen: () => void;
  onToggleAnnotationTool: (tool: 'laser' | 'pen') => void;
  onCycleAnnotationColor: () => void;
  onUndoAnnotation: () => void;
  onClearAnnotations: () => void;
  onToggleFitMode: () => void;
  onSelectStageView: (mode: StageViewMode) => void;
  onToggleRecording: () => void;
  onTakeScreenshot: () => void;
  onQualityOverrideChange: (profile: string) => void;
  onMatchScreen?: () => void;
  onRestoreScreen?: () => void;
  onSecureAttention?: () => void;
  fullscreenActive: boolean;
  onFullscreen: () => void;
  onRequestExit: () => void;
}

// On a phone, move secondary actions into More. Never scroll the call
// controls out of reach or reduce touch targets to squeeze in another icon.
const NARROW_DOCK = '(max-width: 579px)';

function useNarrowDock() {
  const [narrow, setNarrow] = useState(
    () => typeof window !== 'undefined' && Boolean(window.matchMedia?.(NARROW_DOCK).matches),
  );
  useEffect(() => {
    const query = window.matchMedia?.(NARROW_DOCK);
    if (!query) return;
    const sync = () => setNarrow(query.matches);
    sync();
    query.addEventListener('change', sync);
    return () => query.removeEventListener('change', sync);
  }, []);
  return narrow;
}

export function FloatingControlDock({
  pinned,
  isHost,
  meetLocal,
  shareStarting,
  isMeSharing,
  isSomeoneElseSharing,
  activeSharerId,
  otherMembersCount,
  myCanBeControlled,
  anyControlGranted,
  audioMuted,
  annotationTool,
  hasAnnotationContent,
  annotationColor,
  fitMode,
  stageView,
  isRecording,
  drawer,
  onOpen,
  moreActions,
  isDirectRemote,
  activityBadge,
  peopleBadge,
  filesBadge,
  qualityOverride,
  canSetQuality,
  qualityTarget,
  displayMatchAvailable = false,
  displayMatchBusy = false,
  displayMatchRestorable = false,
  secureAttentionAvailable = false,
  canLeaveViewer,
  privacyScreenSupported,
  privacyScreenEnabled,
  privacyScreenBusy,
  privacyScreenHint,
  t,
  onToggleMic,
  onToggleCam,
  onToggleShare,
  onToggleControlAction,
  onToggleAudioMuted,
  onTogglePrivacyScreen,
  onToggleAnnotationTool,
  onCycleAnnotationColor,
  onUndoAnnotation,
  onClearAnnotations,
  onToggleFitMode,
  onSelectStageView,
  onToggleRecording,
  onTakeScreenshot,
  onQualityOverrideChange,
  onMatchScreen,
  onRestoreScreen,
  onSecureAttention,
  fullscreenActive,
  onFullscreen,
  onRequestExit,
}: FloatingControlDockProps) {
  const narrow = useNarrowDock();
  const mic = {
    icon: meetLocal.micOn ? Mic : MicOff,
    label: t('meet.mic'),
    hint: t(meetLocal.micOn ? 'call.mute' : 'call.unmute'),
    active: meetLocal.micOn,
    onClick: onToggleMic,
  };
  const cam = {
    icon: meetLocal.camOn ? Video : VideoOff,
    label: t('meet.cam'),
    hint: t(meetLocal.camOn ? 'call.camOff' : 'call.camOn'),
    active: meetLocal.camOn,
    onClick: onToggleCam,
  };
  const privacyLabel = t(
    privacyScreenEnabled ? 'session.privacyScreenDisable' : 'session.privacyScreenEnable',
  );
  const privacyHint = privacyScreenBusy
    ? t('common.loading')
    : privacyScreenHint
      ? `${privacyLabel} — ${privacyScreenHint}`
      : privacyLabel;
  const close = () => onOpen(null);
  const act = (fn: () => void) => () => {
    fn();
    close();
  };
  const showControl =
    isMeSharing && (anyControlGranted || (otherMembersCount > 0 && myCanBeControlled));
  const fullscreenInMenu = narrow && showControl;
  const fullscreen = (
    <Action
      menu={fullscreenInMenu}
      icon={fullscreenActive ? Minimize2 : Maximize2}
      label={t(fullscreenActive ? 'session.exitFullscreen' : 'session.fullscreen')}
      active={fullscreenActive}
      onClick={fullscreenInMenu ? act(onFullscreen) : onFullscreen}
    />
  );
  const secondaryActions = (
    <>
      <Action
        menu={narrow}
        icon={MessageSquare}
        label={t('call.chat')}
        badge={activityBadge}
        active={drawer === 'activity'}
        onClick={() => onOpen('activity')}
      />
      <Action
        menu={narrow}
        icon={Users}
        label={t('call.people')}
        badge={peopleBadge}
        active={drawer === 'people'}
        onClick={() => onOpen('people')}
      />
      <Action
        menu={narrow}
        icon={Folder}
        label={t('call.files')}
        badge={filesBadge}
        active={drawer === 'files'}
        onClick={() => onOpen('files')}
      />
    </>
  );
  const privacy = privacyScreenSupported && (
    <Action
      menu={narrow}
      icon={EyeOff}
      label={t('session.privacyScreen')}
      hint={privacyHint}
      active={privacyScreenEnabled}
      disabled={privacyScreenBusy}
      onClick={onTogglePrivacyScreen}
    />
  );
  return (
    <>
      <div
        data-touch-ui
        data-chrome={pinned ? undefined : ''}
        className="session-dock pointer-events-none z-30 grid min-w-0 items-center [&>*]:pointer-events-auto"
      >
        <div
          role="toolbar"
          aria-label={t('call.controls')}
          className="dock-group ta-glass flex min-w-0 items-center gap-0.5 rounded-full p-1 max-[320px]:overflow-x-auto max-[320px]:overscroll-contain [scrollbar-width:none]"
        >
          {!isDirectRemote && (
            <>
              <Action {...mic} />
              <Action {...cam} />
            </>
          )}
          <Action
            icon={isMeSharing ? MonitorOff : MonitorUp}
            label={t(
              shareStarting ? 'call.starting' : isMeSharing ? 'call.stopShare' : 'call.share',
            )}
            active={isMeSharing}
            disabled={shareStarting}
            onClick={onToggleShare}
          />
          {showControl && (
            <Action
              icon={MousePointer2}
              label={t(anyControlGranted ? 'call.stopControl' : 'call.allow')}
              active={anyControlGranted}
              onClick={onToggleControlAction}
            />
          )}
          {!narrow && privacy}
          {!fullscreenInMenu && fullscreen}
          {!narrow && secondaryActions}
          <Action
            icon={Ellipsis}
            label={t('call.more')}
            badge={narrow ? activityBadge + peopleBadge + filesBadge : 0}
            active={drawer === 'more'}
            onClick={() => onOpen('more')}
          />
        </div>
        {(isHost || canLeaveViewer) && (
          <Action
            end
            icon={PhoneOff}
            label={t(isHost ? 'call.end' : 'session.leave')}
            onClick={onRequestExit}
          />
        )}
      </div>
      {drawer === 'more' && (
        <SessionPanel title={t('call.more')} onClose={close}>
          <div className="min-h-0 overflow-y-auto px-4 pb-4">
            {narrow && (
              <div className="mb-2 space-y-1 border-b border-line pb-2">
                {fullscreenInMenu && fullscreen}
                {secondaryActions}
                {privacy}
              </div>
            )}
            {moreActions}
            <div className="space-y-1 border-t border-line pt-2">
              {isDirectRemote && (
                <>
                  <Action menu {...mic} label={mic.hint} />
                  <Action menu {...cam} label={cam.hint} />
                </>
              )}
              {isSomeoneElseSharing && (
                <Action
                  menu
                  icon={audioMuted ? VolumeX : Volume2}
                  label={t(audioMuted ? 'call.audioOn' : 'call.audioOff')}
                  active={!audioMuted}
                  onClick={onToggleAudioMuted}
                />
              )}
              {(canSetQuality || (isSomeoneElseSharing && activeSharerId === 'p_host')) && (
                <label className="flex flex-wrap items-center justify-between gap-2 px-4 py-1 text-ink-2">
                  {t('quality.label')}
                  <select
                    aria-label={t('quality.label')}
                    disabled={!canSetQuality}
                    value={qualityOverride || 'auto'}
                    onChange={(e) => onQualityOverrideChange(e.target.value)}
                    className="rounded-full bg-inset px-3 text-sm text-ink"
                  >
                    {(
                      [
                        'auto',
                        'ultra',
                        'high',
                        'fast',
                        'balanced',
                        'saver',
                        'low',
                        'clarity',
                      ] as const
                    ).map((q) => (
                      <option key={q} value={q}>
                        {t(`quality.${q}`)}
                      </option>
                    ))}
                  </select>
                  {(qualityTarget || !canSetQuality) && (
                    <span className="basis-full text-xs text-ink-3">
                      {[!canSetQuality && t('quality.byHost'), qualityTarget]
                        .filter(Boolean)
                        .join(' · ')}
                    </span>
                  )}
                </label>
              )}
              {isSomeoneElseSharing && (
                <Action
                  menu
                  icon={Expand}
                  label={t(fitMode === 'fit' ? 'session.nativePixels' : 'session.fitToScreen')}
                  active={fitMode === 'native'}
                  onClick={act(onToggleFitMode)}
                />
              )}
              {displayMatchAvailable && onMatchScreen && (
                <Action
                  menu
                  icon={Scaling}
                  label={t('session.matchScreen')}
                  disabled={displayMatchBusy}
                  hint={displayMatchBusy ? t('session.displayBusy') : undefined}
                  onClick={act(onMatchScreen)}
                />
              )}
              {displayMatchAvailable && displayMatchRestorable && onRestoreScreen && (
                <Action
                  menu
                  icon={RotateCcw}
                  label={t('session.restoreScreen')}
                  disabled={displayMatchBusy}
                  hint={displayMatchBusy ? t('session.displayBusy') : undefined}
                  onClick={act(onRestoreScreen)}
                />
              )}
              {secureAttentionAvailable && onSecureAttention && (
                <Action
                  menu
                  icon={KeyRound}
                  label={t('session.ctrlAltDel')}
                  onClick={act(onSecureAttention)}
                />
              )}
              {activeSharerId && (
                <>
                  <Action
                    menu
                    icon={Crosshair}
                    label={t('annotate.laser')}
                    active={annotationTool === 'laser'}
                    onClick={act(() => onToggleAnnotationTool('laser'))}
                  />
                  <Action
                    menu
                    icon={PenTool}
                    label={t('annotate.draw')}
                    active={annotationTool === 'pen'}
                    onClick={act(() => onToggleAnnotationTool('pen'))}
                  />
                </>
              )}
              {(annotationTool !== 'off' || hasAnnotationContent) && (
                <>
                  <Button
                    block
                    variant="ghost"
                    className="justify-start!"
                    onClick={onCycleAnnotationColor}
                  >
                    <span
                      className="size-4 rounded-full"
                      style={{ backgroundColor: annotationColor }}
                    />
                    {t('call.color')}
                  </Button>
                  <Action menu icon={Undo2} label={t('annotate.undo')} onClick={onUndoAnnotation} />
                  <Action
                    menu
                    icon={Trash2}
                    label={t('annotate.clear')}
                    onClick={onClearAnnotations}
                  />
                </>
              )}
              {activeSharerId && isSessionRecordingSupported() && (
                <Action
                  menu
                  icon={isRecording ? Square : CircleDot}
                  active={isRecording}
                  label={t(isRecording ? 'record.stop' : 'record.start')}
                  onClick={act(onToggleRecording)}
                />
              )}
              {activeSharerId && (
                <Action
                  menu
                  icon={Camera}
                  label={t('shot.capture')}
                  onClick={act(onTakeScreenshot)}
                />
              )}
              <Action
                menu
                icon={LayoutGrid}
                label={t('stage.grid')}
                active={stageView === 'grid'}
                onClick={act(() => onSelectStageView('grid'))}
              />
              <Action
                menu
                icon={Focus}
                label={t('stage.spotlight')}
                active={stageView === 'spotlight'}
                onClick={act(() => onSelectStageView('spotlight'))}
              />
              {activeSharerId && (
                <Action
                  menu
                  icon={Monitor}
                  label={t('stage.screen')}
                  active={stageView === 'screen'}
                  onClick={act(() => onSelectStageView('screen'))}
                />
              )}
            </div>
          </div>
        </SessionPanel>
      )}
    </>
  );
}

interface ActionProps {
  icon: LucideIcon;
  label: string;
  hint?: string;
  onClick: () => void;
  active?: boolean;
  disabled?: boolean;
  menu?: boolean;
  end?: boolean;
  selectable?: boolean;
  badge?: number;
}

export function Action({
  icon: Icon,
  label,
  hint = label,
  onClick,
  active,
  disabled,
  menu,
  end,
  badge,
  selectable,
}: ActionProps) {
  return (
    <Button
      variant={end ? 'danger' : 'ghost'}
      iconOnly={!menu}
      aria-pressed={active}
      aria-haspopup={end ? 'dialog' : undefined}
      title={hint}
      aria-label={hint.includes(label) ? hint : `${label} · ${hint}`}
      aria-description={badge ? String(badge) : undefined}
      onClick={onClick}
      disabled={disabled}
      className={`relative ${menu ? 'w-full justify-start! text-left whitespace-normal! h-auto! min-h-10 py-2' : 'dock-action'} ${end ? 'dock-end' : active ? 'bg-accent-soft text-accent-text!' : 'text-ink!'}`}
    >
      <Icon size={18} strokeWidth={2} aria-hidden />
      {menu && (
        <span data-selectable={selectable || undefined} className="tabular-nums">
          {label}
        </span>
      )}
      {Boolean(badge) && (
        <span
          aria-hidden
          data-count={badge}
          className={
            menu
              ? 'ml-auto tabular-nums after:content-[attr(data-count)]'
              : 'pointer-events-none absolute -top-0.5 right-0 min-w-4 rounded-full bg-accent px-0.5 text-[11px] leading-4 tabular-nums text-accent-ink after:content-[attr(data-count)]'
          }
        />
      )}
    </Button>
  );
}
