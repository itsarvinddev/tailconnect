import {
  Camera,
  CircleDot,
  Crosshair,
  Expand,
  EyeOff,
  Focus,
  KeyRound,
  LayoutGrid,
  Maximize2,
  Mic,
  MicOff,
  Minimize2,
  Monitor,
  MonitorOff,
  MonitorUp,
  MousePointer2,
  PenTool,
  RotateCcw,
  Scaling,
  Square,
  Trash2,
  Undo2,
  Video,
  VideoOff,
  Volume2,
  VolumeX,
} from 'lucide-react';
import type { AnnotationTool } from '../../../lib/annotations';
import type { I18n } from '../../../lib/i18n';
import type { StageViewMode } from '../../../lib/meetLayout';
import { formatRecordingDuration, isSessionRecordingSupported } from '../../../lib/recorder';
import type { MeetLocalState } from '../../../lib/webrtc';

export interface FloatingControlDockProps {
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
  recordingSec: number;
  qualityOverride: string;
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
  onEndSession: () => void;
  onLeaveSession: () => void;
}

/**
 * Unified floating bottom action toolbar (Host A and Joined Member B):
 * Meet media, Screen Share, Remote Control, Annotation tools, Stage layout,
 * Recording, Screenshot, Quality selector, Fullscreen, and End/Leave.
 */
export function FloatingControlDock({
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
  recordingSec,
  qualityOverride,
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
  onEndSession,
  onLeaveSession,
}: FloatingControlDockProps) {
  return (
    <div
      data-touch-ui="true"
      role="toolbar"
      aria-label="Meeting controls"
      onPointerDown={(e) => e.stopPropagation()}
      onPointerMove={(e) => e.stopPropagation()}
      onPointerUp={(e) => e.stopPropagation()}
      className="ta-dock-shadow absolute bottom-3.5 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1 rounded-[10px] border border-line-strong bg-dock p-1 backdrop-blur-md"
    >
      <button
        type="button"
        aria-label={meetLocal.micOn ? 'Mute microphone' : 'Unmute microphone'}
        title={meetLocal.micOn ? 'Mute mic' : 'Unmute mic'}
        onClick={onToggleMic}
        className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
          meetLocal.micOn
            ? 'bg-accent-soft text-accent-text'
            : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
        }`}
      >
        {meetLocal.micOn ? <Mic className="h-4 w-4" /> : <MicOff className="h-4 w-4" />}
      </button>

      <button
        type="button"
        aria-label={meetLocal.camOn ? 'Turn camera off' : 'Turn camera on'}
        title={meetLocal.camOn ? 'Turn camera off' : 'Turn camera on'}
        onClick={onToggleCam}
        className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
          meetLocal.camOn
            ? 'bg-accent-soft text-accent-text'
            : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
        }`}
      >
        {meetLocal.camOn ? <Video className="h-4 w-4" /> : <VideoOff className="h-4 w-4" />}
      </button>

      <button
        type="button"
        disabled={shareStarting}
        onClick={onToggleShare}
        className={`inline-flex h-8 items-center gap-1.5 rounded-md px-3 text-xs font-medium transition disabled:opacity-50 ${
          isMeSharing
            ? 'bg-live-soft text-live-text hover:bg-surface-hover'
            : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
        }`}
      >
        {isMeSharing ? (
          <>
            <MonitorOff className="h-3.5 w-3.5" />
            Stop Share
          </>
        ) : (
          <>
            <MonitorUp className="h-3.5 w-3.5" />
            {shareStarting ? 'Starting…' : 'Share Screen'}
          </>
        )}
      </button>

      {isMeSharing && otherMembersCount > 0 && myCanBeControlled && (
        <button
          type="button"
          onClick={onToggleControlAction}
          className={`inline-flex h-8 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition ${
            anyControlGranted
              ? 'bg-warn text-black hover:brightness-110'
              : 'border border-line-strong bg-surface text-ink hover:bg-surface-hover'
          }`}
        >
          <MousePointer2 className="h-3.5 w-3.5" />
          {anyControlGranted ? 'Stop Control' : 'Allow Control'}
        </button>
      )}

      <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

      {isSomeoneElseSharing && (
        <button
          type="button"
          aria-label={audioMuted ? 'Unmute shared audio' : 'Mute shared audio'}
          title={audioMuted ? 'Unmute shared audio' : 'Mute shared audio'}
          onClick={onToggleAudioMuted}
          className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
            audioMuted
              ? 'text-ink-2 hover:bg-surface-hover hover:text-ink'
              : 'bg-accent-soft text-accent-text'
          }`}
        >
          {audioMuted ? <VolumeX className="h-4 w-4" /> : <Volume2 className="h-4 w-4" />}
        </button>
      )}

      {Boolean(activeSharerId) && (
        <>
          <button
            type="button"
            aria-label={t('annotate.laser')}
            title={t('annotate.laser')}
            onClick={() => onToggleAnnotationTool('laser')}
            className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
              annotationTool === 'laser'
                ? 'bg-accent-soft text-accent-text'
                : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
            }`}
          >
            <Crosshair className="h-3.5 w-3.5" />
          </button>

          <button
            type="button"
            aria-label={t('annotate.draw')}
            title={t('annotate.draw')}
            onClick={() => onToggleAnnotationTool('pen')}
            className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
              annotationTool === 'pen'
                ? 'bg-accent-soft text-accent-text'
                : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
            }`}
          >
            <PenTool className="h-3.5 w-3.5" />
          </button>
        </>
      )}

      {(annotationTool !== 'off' || hasAnnotationContent) && (
        <>
          <button
            type="button"
            aria-label="Cycle annotation color"
            title="Cycle annotation color"
            onClick={onCycleAnnotationColor}
            className="inline-flex h-8 w-7 items-center justify-center rounded-md transition hover:bg-surface-hover"
          >
            <span
              className="h-3 w-3 rounded-full ring-1 ring-white/40"
              style={{ backgroundColor: annotationColor }}
            />
          </button>
          <button
            type="button"
            aria-label={t('annotate.undo')}
            title={t('annotate.undo')}
            onClick={onUndoAnnotation}
            className="inline-flex h-8 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
          >
            <Undo2 className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            aria-label={t('annotate.clear')}
            title={t('annotate.clear')}
            onClick={onClearAnnotations}
            className="inline-flex h-8 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-danger-soft hover:text-danger-text"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </>
      )}

      {isSomeoneElseSharing && (
        <button
          type="button"
          aria-label="Toggle fit mode"
          title={fitMode === 'fit' ? t('session.nativePixels') : t('session.fitToScreen')}
          onClick={onToggleFitMode}
          className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
            fitMode === 'native'
              ? 'bg-accent-soft text-accent-text'
              : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
          }`}
        >
          <Expand className="h-3.5 w-3.5" />
        </button>
      )}

      <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

      <button
        type="button"
        aria-label={t('stage.grid')}
        aria-pressed={stageView === 'grid'}
        title={t('stage.grid')}
        onClick={() => onSelectStageView('grid')}
        className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
          stageView === 'grid'
            ? 'bg-accent-soft text-accent-text'
            : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
        }`}
      >
        <LayoutGrid className="h-3.5 w-3.5" />
      </button>

      <button
        type="button"
        aria-label={t('stage.spotlight')}
        aria-pressed={stageView === 'spotlight'}
        title={t('stage.spotlight')}
        onClick={() => onSelectStageView('spotlight')}
        className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
          stageView === 'spotlight'
            ? 'bg-accent-soft text-accent-text'
            : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
        }`}
      >
        <Focus className="h-3.5 w-3.5" />
      </button>

      {Boolean(activeSharerId) && (
        <button
          type="button"
          aria-label={t('stage.screen')}
          aria-pressed={stageView === 'screen'}
          title={t('stage.screen')}
          onClick={() => onSelectStageView('screen')}
          className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
            stageView === 'screen'
              ? 'bg-accent-soft text-accent-text'
              : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
          }`}
        >
          <Monitor className="h-3.5 w-3.5" />
        </button>
      )}

      {Boolean(activeSharerId) && isSessionRecordingSupported() && (
        <button
          type="button"
          aria-label={isRecording ? t('record.stop') : t('record.start')}
          title={isRecording ? t('record.stop') : t('record.start')}
          onClick={onToggleRecording}
          className={`inline-flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-[11px] font-medium transition ${
            isRecording
              ? 'bg-danger-soft text-danger-text'
              : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
          }`}
        >
          {isRecording ? (
            <>
              <Square className="h-3 w-3 fill-current" />
              <span className="font-mono tabular-nums">
                {formatRecordingDuration(recordingSec)}
              </span>
            </>
          ) : (
            <CircleDot className="h-3.5 w-3.5" />
          )}
        </button>
      )}

      {Boolean(activeSharerId) && (
        <button
          type="button"
          aria-label={t('shot.capture')}
          title={t('shot.capture')}
          onClick={onTakeScreenshot}
          className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
        >
          <Camera className="h-3.5 w-3.5" />
        </button>
      )}

      {!isHost && isSomeoneElseSharing && activeSharerId === 'p_host' && (
        <select
          aria-label={t('quality.label')}
          title={t('quality.label')}
          value={qualityOverride || 'auto'}
          onChange={(e) => onQualityOverrideChange(e.target.value)}
          className="h-7 rounded border border-line-strong bg-surface px-1.5 text-[11px] font-medium text-ink-2 focus:border-accent focus:outline-none"
        >
          <option value="auto">{t('quality.auto')}</option>
          <option value="ultra">{t('quality.ultra')}</option>
          <option value="high">{t('quality.high')}</option>
          <option value="balanced">{t('quality.balanced')}</option>
          <option value="saver">{t('quality.saver')}</option>
          <option value="low">{t('quality.low')}</option>
          <option value="clarity">{t('quality.clarity')}</option>
        </select>
      )}

      {displayMatchAvailable && onMatchScreen && (
        <button
          type="button"
          disabled={displayMatchBusy}
          aria-label={t('session.matchScreen')}
          title={t('session.matchScreen')}
          onClick={onMatchScreen}
          className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink disabled:opacity-50"
        >
          <Scaling className="h-3.5 w-3.5" />
        </button>
      )}

      {displayMatchAvailable && displayMatchRestorable && onRestoreScreen && (
        <button
          type="button"
          disabled={displayMatchBusy}
          aria-label={t('session.restoreScreen')}
          title={t('session.restoreScreen')}
          onClick={onRestoreScreen}
          className="inline-flex h-8 w-8 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink disabled:opacity-50"
        >
          <RotateCcw className="h-3.5 w-3.5" />
        </button>
      )}

      {secureAttentionAvailable && onSecureAttention && (
        <button
          type="button"
          aria-label={t('session.ctrlAltDel')}
          title={t('session.ctrlAltDel')}
          onClick={onSecureAttention}
          className="inline-flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-[11px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
        >
          <KeyRound className="h-3.5 w-3.5" />
          <span className="hidden sm:inline">Ctrl+Alt+Del</span>
        </button>
      )}

      {privacyScreenSupported && (
        <button
          type="button"
          disabled={privacyScreenBusy}
          aria-pressed={privacyScreenEnabled}
          aria-label={
            privacyScreenEnabled
              ? t('session.privacyScreenDisable')
              : t('session.privacyScreenEnable')
          }
          title={
            privacyScreenHint
              ? `${privacyScreenEnabled ? t('session.privacyScreenDisable') : t('session.privacyScreenEnable')} — ${privacyScreenHint}`
              : privacyScreenEnabled
                ? t('session.privacyScreenDisable')
                : t('session.privacyScreenEnable')
          }
          onClick={onTogglePrivacyScreen}
          className={`inline-flex h-8 items-center justify-center gap-1.5 rounded-md px-2 text-[11px] font-medium transition disabled:opacity-50 ${
            privacyScreenEnabled
              ? 'bg-warn-soft text-warn-text'
              : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
          }`}
        >
          <EyeOff className="h-3.5 w-3.5" />
          <span className="hidden sm:inline">{t('session.privacyScreen')}</span>
        </button>
      )}

      <button
        type="button"
        aria-label={t(fullscreenActive ? 'session.exitFullscreen' : 'session.fullscreen')}
        aria-pressed={fullscreenActive}
        title={t(fullscreenActive ? 'session.exitFullscreen' : 'session.fullscreen')}
        onClick={onFullscreen}
        className={`inline-flex h-8 w-8 items-center justify-center rounded-md transition ${
          fullscreenActive
            ? 'bg-accent-soft text-accent'
            : 'text-ink-2 hover:bg-surface-hover hover:text-ink'
        }`}
      >
        {fullscreenActive ? (
          <Minimize2 className="h-3.5 w-3.5" />
        ) : (
          <Maximize2 className="h-3.5 w-3.5" />
        )}
      </button>

      <span className="mx-0.5 h-4 w-px bg-line-strong" aria-hidden="true" />

      {isHost ? (
        <button
          type="button"
          onClick={onEndSession}
          className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
        >
          End
        </button>
      ) : (
        canLeaveViewer && (
          <button
            type="button"
            onClick={onLeaveSession}
            className="inline-flex h-8 items-center justify-center rounded-md bg-danger px-3 text-xs font-semibold text-white transition hover:brightness-110"
          >
            {t('session.leave')}
          </button>
        )
      )}
    </div>
  );
}
