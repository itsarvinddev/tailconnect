import type { CaptureStatusResponse, MeetParticipant } from '@tailassist/protocol';
import {
  Eye,
  EyeOff,
  LayoutGrid,
  Loader2,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  PenTool,
} from 'lucide-react';
import { Button } from '../../../components/ui/Button';
import type { AnnotationTool } from '../../../lib/annotations';
import type { LocalShareStatusResponse } from '../../../lib/api';
import { type I18n, t } from '../../../lib/i18n';
import { resolveParticipantLabel } from '../../../lib/meet';
import { formatElapsedClock } from '../sessionHelpers';

export interface RemoteScreenIndicatorsProps {
  canControl: boolean;
  annotationTool: AnnotationTool;
  dualCursorActive: boolean;
  remoteVideoReady: boolean;
  iceUdpHintVisible: boolean;
  t: I18n['t'];
  onResumeControl: () => void;
}

export function RemoteScreenIndicators({
  canControl,
  annotationTool,
  dualCursorActive,
  remoteVideoReady,
  iceUdpHintVisible,
  t,
  onResumeControl,
}: RemoteScreenIndicatorsProps) {
  return (
    <>
      {canControl && (annotationTool !== 'off' || dualCursorActive) && (
        <div
          data-touch-ui
          data-chrome
          className="ta-glass absolute bottom-36 left-1/2 z-20 flex max-w-[96%] -translate-x-1/2 flex-wrap items-center gap-2 rounded-card p-2 text-sm"
        >
          {annotationTool !== 'off' && (
            <Button onClick={onResumeControl} icon={<PenTool size={16} />}>
              {t('call.resume')}
            </Button>
          )}
          {dualCursorActive && (
            <span className="inline-flex items-center gap-2 px-2">
              <MousePointer2 size={16} />
              {t('call.dual')}
            </span>
          )}
        </div>
      )}
      {!remoteVideoReady && !iceUdpHintVisible && (
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center px-6">
          <p
            role="status"
            className="flex items-center gap-3 rounded-2xl bg-surface px-5 py-4 text-center text-sm text-ink-2"
          >
            <Loader2
              size={18}
              aria-hidden
              className="shrink-0 text-accent-text motion-safe:animate-spin"
            />
            {t('diag.waitingFrames')}
          </p>
        </div>
      )}
    </>
  );
}

interface LocalControlHudProps {
  isDirectRemote: boolean;
  inAppHudHidden: boolean;
  inAppHudSec: number;
  myGrantedControllers: string[];
  roomMembers: MeetParticipant[];
  onSetHudHidden: (hidden: boolean) => void;
  onClearAnnotations: () => void;
  onPanicCut: () => void;
}

export function LocalControlHud({
  isDirectRemote,
  inAppHudHidden,
  inAppHudSec,
  myGrantedControllers,
  roomMembers,
  onSetHudHidden,
  onClearAnnotations,
  onPanicCut,
}: LocalControlHudProps) {
  const controllers = myGrantedControllers
    .map((id) => resolveParticipantLabel(id, roomMembers))
    .join(', ');
  return (
    <div
      data-touch-ui
      className="ta-glass mx-auto flex w-fit max-w-full flex-wrap items-center justify-center gap-2 rounded-card p-2 text-sm"
    >
      {inAppHudHidden ? (
        <Button
          variant="ghost"
          onClick={() => onSetHudHidden(false)}
          title={t('call.show')}
          aria-label={t('call.show')}
          icon={<Eye size={16} />}
        >
          {formatElapsedClock(inAppHudSec)}
        </Button>
      ) : (
        <>
          <span className="ml-2 size-2 rounded-full bg-warn" />
          <span className="text-ink-2">
            {t(isDirectRemote ? 'session.direct' : 'session.remoteSession')}
          </span>
          <span data-selectable className="max-w-44 truncate" title={controllers}>
            {controllers}
          </span>
          <span className="tabular-nums text-ink-2">{formatElapsedClock(inAppHudSec)}</span>
          <Button
            variant="ghost"
            iconOnly
            aria-label={t('annotate.clear')}
            title={t('annotate.clear')}
            onClick={onClearAnnotations}
          >
            <PenTool size={16} />
          </Button>
          <Button
            variant="ghost"
            iconOnly
            aria-label={t('call.hide')}
            title={t('call.hide')}
            onClick={() => onSetHudHidden(true)}
          >
            <EyeOff size={16} />
          </Button>
          <Button variant="primary" title={t('call.panic')} onClick={onPanicCut}>
            {t('call.stopControl')}
          </Button>
        </>
      )}
    </div>
  );
}

export interface LocalShareStageOverlayProps {
  isHost: boolean;
  anyControlGranted: boolean;
  otherMembersCount: number;
  myCanBeControlled: boolean;
  hasLocalPreviewStream: boolean;
  nativeCapture: CaptureStatusResponse | null;
  localDaemonStatus: LocalShareStatusResponse | null;
  onToggleControlAction: () => void;
  onSwitchDisplay: () => void;
  onStopShare: () => void;
}

/**
 * Local native screen share status card
 * rendered on the stage when this participant is sharing their screen.
 */
export function LocalShareStageOverlay({
  isHost,
  anyControlGranted,
  otherMembersCount,
  myCanBeControlled,
  hasLocalPreviewStream,
  nativeCapture,
  localDaemonStatus,
  onToggleControlAction,
  onSwitchDisplay,
  onStopShare,
}: LocalShareStageOverlayProps) {
  const display = isHost
    ? (nativeCapture?.displays.find((d) => d.id === nativeCapture.active_display_id)?.name ??
      nativeCapture?.active_display_id)
    : (localDaemonStatus?.displays?.find((d) => d.id === localDaemonStatus.display_id)?.name ??
      localDaemonStatus?.display_id);
  const codec = isHost
    ? nativeCapture?.active_codec === 'h265_hdr' || nativeCapture?.active_hdr
      ? 'HEVC HDR'
      : nativeCapture?.active_codec === 'h265'
        ? 'HEVC'
        : nativeCapture?.active_codec
    : localDaemonStatus?.codec;
  const frames = isHost ? nativeCapture?.frames_sent : localDaemonStatus?.frames_sent;
  return (
    <>
      {!hasLocalPreviewStream && (
        <div className="mx-4 max-h-[60%] max-w-sm space-y-3 overflow-auto rounded-card bg-surface p-6 text-center text-sm shadow-card">
          <MonitorUp size={20} className="mx-auto text-accent-text" />
          <h2 className="font-display text-xl font-bold">{t('call.sharing')}</h2>
          <p data-selectable className="tabular-nums text-ink-2 [overflow-wrap:anywhere]">
            {[
              display,
              codec?.toUpperCase(),
              frames !== undefined ? `${t('call.frames')} · ${frames.toLocaleString()}` : '',
            ]
              .filter(Boolean)
              .join(' · ')}
          </p>
          <p className="text-ink-2">
            {otherMembersCount === 0
              ? t('call.waiting')
              : anyControlGranted
                ? t('call.panic')
                : !myCanBeControlled
                  ? t('session.inputUnavailable')
                  : t('session.viewOnly')}
          </p>
          <div className="flex flex-wrap justify-center gap-2">
            {otherMembersCount > 0 && myCanBeControlled && (
              <Button
                variant="primary"
                onClick={onToggleControlAction}
                icon={<MousePointer2 size={16} />}
              >
                {t(anyControlGranted ? 'call.stopControl' : 'call.allow')}
              </Button>
            )}
            {isHost && (
              <Button onClick={onSwitchDisplay} icon={<Monitor size={16} />}>
                {t('call.switchDisplay')}
              </Button>
            )}
            <Button onClick={onStopShare} icon={<MonitorOff size={16} />}>
              {t('call.stopShare')}
            </Button>
          </div>
        </div>
      )}
    </>
  );
}

export interface EmptyScreenStageProps {
  shareStarting: boolean;
  onStartShare: () => void;
  onBackToGrid: () => void;
}

export function EmptyScreenStage({
  shareStarting,
  onStartShare,
  onBackToGrid,
}: EmptyScreenStageProps) {
  return (
    <div className="mx-4 max-w-sm space-y-4 rounded-card bg-surface p-6 text-center shadow-card">
      <MonitorUp size={20} className="mx-auto text-accent-text" />
      <h2 className="font-display text-xl font-bold">{t('call.noShare')}</h2>
      <div className="flex flex-wrap justify-center gap-2">
        <Button
          variant="primary"
          disabled={shareStarting}
          onClick={onStartShare}
          icon={<MonitorUp size={16} />}
        >
          {t(shareStarting ? 'call.starting' : 'call.share')}
        </Button>
        <Button onClick={onBackToGrid} icon={<LayoutGrid size={16} />}>
          {t('stage.grid')}
        </Button>
      </div>
    </div>
  );
}
