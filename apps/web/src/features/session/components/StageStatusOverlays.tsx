import type { CaptureStatusResponse, MeetParticipant } from '@tailassist/protocol';
import {
  Eye,
  EyeOff,
  Keyboard,
  LayoutGrid,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  PenTool,
} from 'lucide-react';
import type { AnnotationTool } from '../../../lib/annotations';
import type { LocalShareStatusResponse } from '../../../lib/api';
import type { I18n } from '../../../lib/i18n';
import { resolveParticipantLabel } from '../../../lib/meet';
import { formatElapsedClock } from '../sessionHelpers';

export interface RemoteScreenIndicatorsProps {
  activeSharerName: string;
  canControl: boolean;
  annotationTool: AnnotationTool;
  dualCursorActive: boolean;
  remoteVideoReady: boolean;
  iceUdpHintVisible: boolean;
  t: I18n['t'];
  onResumeControl: () => void;
}

/**
 * Top-left sharer indicator pills + connecting spinner rendered on the stage
 * when another member is sharing their screen.
 */
export function RemoteScreenIndicators({
  activeSharerName,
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
      <div
        data-touch-ui="true"
        onPointerDown={(e) => e.stopPropagation()}
        onPointerMove={(e) => e.stopPropagation()}
        onPointerUp={(e) => e.stopPropagation()}
        className="absolute top-3 left-3 z-20 flex flex-wrap items-center gap-2"
      >
        <div className="flex items-center gap-2 rounded-full border border-line-strong bg-dock px-3 py-1 text-[11.5px] font-medium text-ink backdrop-blur-md">
          <span className="h-1.5 w-1.5 rounded-full bg-live" />
          <span>{activeSharerName}’s screen</span>
        </div>
        {canControl && annotationTool === 'off' && (
          <div
            title="Full keyboard and mouse control active — type directly as if seated at the remote computer (click Fullscreen to capture OS shortcuts too)"
            className="hidden items-center gap-1.5 rounded-full border border-live/35 bg-dock px-2.5 py-1 text-[11px] font-medium text-live-text backdrop-blur-md sm:flex"
          >
            <Keyboard className="h-3 w-3" />
            <span>Full Keyboard</span>
          </div>
        )}
        {canControl && annotationTool !== 'off' && (
          <button
            type="button"
            onClick={onResumeControl}
            title="Remote cursor and keyboard control are paused while annotating — click or press Esc to resume control"
            className="flex items-center gap-1.5 rounded-full border border-warn/50 bg-dock px-2.5 py-1 text-[11px] font-medium text-warn-text backdrop-blur-md transition hover:bg-surface"
          >
            <PenTool className="h-3 w-3" />
            <span>{annotationTool === 'laser' ? 'Laser' : 'Draw'} Mode · Cursor Locked</span>
            <span className="rounded bg-warn-soft px-1.5 py-0.5 text-[10px] font-semibold">
              Resume (Esc)
            </span>
          </button>
        )}
        {dualCursorActive && canControl && (
          <div
            title="The main user is moving their mouse — your pointer is displayed as a named virtual cursor on both screens"
            className="flex items-center gap-1.5 rounded-full border border-accent-border bg-accent-soft px-2.5 py-1 text-[11px] font-medium text-accent-text backdrop-blur-md"
          >
            <MousePointer2 className="h-3 w-3" />
            <span>Dual pointer active</span>
          </div>
        )}
      </div>

      {!remoteVideoReady && (
        <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
          <div className="h-8 w-8 animate-spin rounded-full border-2 border-white/15 border-t-accent" />
          <p className="mt-4 text-sm font-medium text-white">
            Connecting to {activeSharerName}’s screen…
          </p>
          <p className="mt-1 text-xs text-[#8F98A8]">{t('session.videoStartsAutomatically')}</p>
          {iceUdpHintVisible && (
            <p className="mt-3 max-w-md rounded-md border border-warn/40 bg-warn-soft/20 px-3 py-2 text-xs leading-relaxed text-warn-text">
              {t('diag.iceUdpFirewallHint')}
            </p>
          )}
        </div>
      )}
    </>
  );
}

export interface LocalShareStageOverlayProps {
  isHost: boolean;
  isDirectRemote: boolean;
  anyControlGranted: boolean;
  inAppHudHidden: boolean;
  inAppHudSec: number;
  myGrantedControllers: string[];
  roomMembers: MeetParticipant[];
  otherMembersCount: number;
  myCanBeControlled: boolean;
  hasLocalPreviewStream: boolean;
  nativeCapture: CaptureStatusResponse | null;
  localDaemonStatus: LocalShareStatusResponse | null;
  onSetHudHidden: (hidden: boolean) => void;
  onClearAnnotations: () => void;
  onPanicCut: () => void;
  onToggleControlAction: () => void;
  onSwitchDisplay: () => void;
  onStopShare: () => void;
}

/**
 * In-app hideable Remote Control HUD + local native screen share status card
 * rendered on the stage when this participant is sharing their screen.
 */
export function LocalShareStageOverlay({
  isHost,
  isDirectRemote,
  anyControlGranted,
  inAppHudHidden,
  inAppHudSec,
  myGrantedControllers,
  roomMembers,
  otherMembersCount,
  myCanBeControlled,
  hasLocalPreviewStream,
  nativeCapture,
  localDaemonStatus,
  onSetHudHidden,
  onClearAnnotations,
  onPanicCut,
  onToggleControlAction,
  onSwitchDisplay,
  onStopShare,
}: LocalShareStageOverlayProps) {
  return (
    <>
      {/* Floating Hideable Remote Control Active Indicator (in-app mirror of native OS HUD) */}
      {anyControlGranted && (
        <div
          data-touch-ui="true"
          onPointerDown={(e) => e.stopPropagation()}
          className="absolute top-3 left-1/2 z-30 -translate-x-1/2"
        >
          {inAppHudHidden ? (
            <button
              type="button"
              onClick={() => onSetHudHidden(false)}
              title="Show Remote Control indicator"
              className="ta-dock-shadow inline-flex items-center gap-2 rounded-full border border-warn/55 bg-dock px-3 py-1 text-[11px] font-medium text-warn-text backdrop-blur-md transition hover:bg-surface"
            >
              <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
              <span className="font-mono text-[10.5px] text-ink-2">
                {formatElapsedClock(inAppHudSec)}
              </span>
              <Eye className="h-3 w-3" />
            </button>
          ) : (
            <div className="ta-dock-shadow flex items-center gap-2 rounded-full border border-warn/55 bg-dock py-1 pr-1.5 pl-3 text-[11.5px] font-medium text-ink backdrop-blur-md">
              <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
              <span className="rounded-full bg-warn-soft px-2 py-0.5 font-mono text-[9.5px] font-bold tracking-wide text-warn-text">
                {isDirectRemote ? 'DIRECT' : 'REMOTE'}
              </span>
              <span className="max-w-[160px] truncate">
                {myGrantedControllers
                  .map((id) => resolveParticipantLabel(id, roomMembers))
                  .join(', ')}
              </span>
              <span className="font-mono text-[10.5px] text-ink-3">
                {formatElapsedClock(inAppHudSec)}
              </span>
              <span className="h-3.5 w-px bg-line-strong" aria-hidden="true" />
              <button
                type="button"
                onClick={onClearAnnotations}
                title="Clear on-screen drawings"
                className="inline-flex h-6 items-center rounded-full border border-line-strong bg-surface px-2 text-[10.5px] font-medium text-ink-2 transition hover:text-ink"
              >
                Clear
              </button>
              <button
                type="button"
                onClick={() => onSetHudHidden(true)}
                title="Collapse indicator"
                className="inline-flex h-6 items-center gap-1 rounded-full border border-line-strong bg-surface px-2 text-[10.5px] font-medium text-ink-2 transition hover:text-ink"
              >
                <EyeOff className="h-3 w-3" />
                Hide
              </button>
              <button
                type="button"
                onClick={onPanicCut}
                className="inline-flex h-6 items-center rounded-full bg-danger px-2.5 text-[10.5px] font-semibold text-white transition hover:brightness-110"
              >
                Stop
              </button>
            </div>
          )}
        </div>
      )}

      {!hasLocalPreviewStream && (
        <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
          <div className="flex h-12 w-12 items-center justify-center rounded-xl border border-live/30 bg-live-soft text-live-text">
            <MonitorUp className="h-5 w-5" />
          </div>
          <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
            You are sharing your screen
          </h2>
          <p className="mt-1 max-w-md font-mono text-xs text-[#B4BCCB]">
            {isHost
              ? `${
                  nativeCapture?.displays.find((d) => d.id === nativeCapture.active_display_id)
                    ?.name ??
                  nativeCapture?.active_display_id ??
                  'Display'
                } · ${nativeCapture?.active_codec === 'h265_hdr' || nativeCapture?.active_hdr ? 'HEVC HDR' : nativeCapture?.active_codec === 'h265' ? 'HEVC' : (nativeCapture?.active_codec ?? 'vp8').toUpperCase()} · ${(nativeCapture?.frames_sent ?? 0).toLocaleString()} frames sent`
              : `${
                  localDaemonStatus?.displays?.find((d) => d.id === localDaemonStatus.display_id)
                    ?.name ??
                  localDaemonStatus?.display_id ??
                  'Display'
                } · ${(localDaemonStatus?.codec ?? 'vp8').toUpperCase()} · ${(localDaemonStatus?.frames_sent ?? 0).toLocaleString()} frames sent`}
          </p>
          <p className="mt-1.5 max-w-sm text-xs leading-relaxed text-[#8F98A8]">
            {otherMembersCount > 0
              ? anyControlGranted
                ? 'Remote mouse & keyboard control is active on your computer. Press Ctrl+Alt+Shift+Backspace anytime to stop.'
                : myCanBeControlled
                  ? 'Members can view your screen. Click Allow Control whenever you want to hand over mouse & keyboard.'
                  : 'Members can view your screen. Enable local Accessibility input permissions to allow remote control.'
              : 'Waiting for other members to join the meeting.'}
          </p>
          <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
            {otherMembersCount > 0 && myCanBeControlled && (
              <button
                type="button"
                onClick={onToggleControlAction}
                className={`inline-flex h-8 items-center gap-1.5 rounded-md px-3.5 text-xs font-medium transition ${
                  anyControlGranted
                    ? 'bg-warn text-black hover:brightness-110'
                    : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
                }`}
              >
                <MousePointer2 className="h-3.5 w-3.5" />
                {anyControlGranted ? 'Stop Remote Control' : 'Allow Remote Control'}
              </button>
            )}
            {isHost && (
              <button
                type="button"
                onClick={onSwitchDisplay}
                className="inline-flex h-8 items-center gap-1.5 rounded-md border border-white/15 bg-white/10 px-3.5 text-xs font-medium text-white transition hover:bg-white/15"
              >
                <Monitor className="h-3.5 w-3.5" />
                Switch Display
              </button>
            )}
            <button
              type="button"
              onClick={onStopShare}
              className="inline-flex h-8 items-center gap-1.5 rounded-md bg-danger/90 px-3.5 text-xs font-medium text-white transition hover:bg-danger"
            >
              <MonitorOff className="h-3.5 w-3.5" />
              Stop Sharing
            </button>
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
    <div className="absolute inset-0 flex flex-col items-center justify-center p-6 text-center">
      <div className="flex h-12 w-12 items-center justify-center rounded-xl border border-white/10 bg-white/5 text-[#B8C8FF]">
        <MonitorUp className="h-5 w-5" />
      </div>
      <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
        No one is sharing a screen
      </h2>
      <p className="mt-1 max-w-sm text-xs leading-relaxed text-[#9EA6B4]">
        Any member in this meeting can share their screen and allow remote control whenever needed.
      </p>
      <div className="mt-5 flex flex-wrap items-center justify-center gap-2">
        <button
          type="button"
          disabled={shareStarting}
          onClick={onStartShare}
          className="ta-primary-shadow inline-flex h-9 items-center gap-2 rounded-md bg-accent px-4 text-xs font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-50"
        >
          <MonitorUp className="h-4 w-4" />
          {shareStarting ? 'Starting Share…' : 'Share Screen'}
        </button>
        <button
          type="button"
          onClick={onBackToGrid}
          className="inline-flex h-9 items-center gap-1.5 rounded-md border border-white/15 bg-white/5 px-3.5 text-xs font-medium text-[#D6DCE8] transition hover:bg-white/10"
        >
          <LayoutGrid className="h-3.5 w-3.5" />
          Back to Meet Grid
        </button>
      </div>
    </div>
  );
}
