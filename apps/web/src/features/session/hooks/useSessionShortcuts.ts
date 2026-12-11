import { type Dispatch, type RefObject, type SetStateAction, useEffect } from 'react';
import type { AnnotationTool } from '../../../lib/annotations';
import { shouldHandlePttKey } from '../../../lib/audio/ptt';
import type { StageViewMode } from '../../../lib/meetLayout';
import { resolveSessionShortcut } from '../../../lib/shortcuts';
import type { TailAssistWebRTC } from '../../../lib/webrtc';

export interface UseSessionShortcutsOptions {
  isHost: boolean;
  isMeSharing: boolean;
  pttEnabled: boolean;
  remoteControlKeyCapture: boolean;
  shortcutsOpen: boolean;
  qrOpen: boolean;
  annotationTool: AnnotationTool;
  hostMeetRef: RefObject<TailAssistWebRTC | null>;
  rtcRef: RefObject<TailAssistWebRTC | null>;
  stageRef: RefObject<HTMLDivElement | null>;
  setStageView: Dispatch<SetStateAction<StageViewMode>>;
  setAnnotationTool: Dispatch<SetStateAction<AnnotationTool>>;
  setHudVisible: Dispatch<SetStateAction<boolean>>;
  setShortcutsOpen: Dispatch<SetStateAction<boolean>>;
  setQrOpen: Dispatch<SetStateAction<boolean>>;
  handlePttPressChange: (pressed: boolean) => void;
  handleToggleRecording: () => Promise<void>;
  handleTakeScreenshot: () => Promise<void>;
  handlePanicCut: () => Promise<void>;
}

/**
 * Registers safe session keyboard shortcuts, Spacebar Push-to-Talk, and the
 * global Ctrl+Alt+Shift+Backspace panic revoke shortcut.
 */
export function useSessionShortcuts({
  isHost,
  isMeSharing,
  pttEnabled,
  remoteControlKeyCapture,
  shortcutsOpen,
  qrOpen,
  annotationTool,
  hostMeetRef,
  rtcRef,
  stageRef,
  setStageView,
  setAnnotationTool,
  setHudVisible,
  setShortcutsOpen,
  setQrOpen,
  handlePttPressChange,
  handleToggleRecording,
  handleTakeScreenshot,
  handlePanicCut,
}: UseSessionShortcutsOptions) {
  // Push-to-Talk (Spacebar hold) + Safe Session Keyboard Shortcuts (`?` cheat sheet).
  // Automatically pauses whenever typing in inputs or when remote HID control is active.
  useEffect(() => {
    const modalOpen = shortcutsOpen || qrOpen;
    const onKeyDown = (event: KeyboardEvent) => {
      if (
        shouldHandlePttKey(event, 'down', {
          pttEnabled,
          remoteControlActive: remoteControlKeyCapture,
          modalOpen,
        })
      ) {
        event.preventDefault();
        handlePttPressChange(true);
        return;
      }

      const action = resolveSessionShortcut(event, {
        remoteControlActive: remoteControlKeyCapture,
        modalOpen,
        isHost,
      });
      if (!action) return;
      event.preventDefault();

      switch (action) {
        case 'toggle_mic': {
          const target = isHost ? hostMeetRef.current : rtcRef.current;
          void target?.toggleMeetMic();
          break;
        }
        case 'toggle_cam': {
          const target = isHost ? hostMeetRef.current : rtcRef.current;
          void target?.toggleMeetCam();
          break;
        }
        case 'toggle_laser':
          setStageView('screen');
          setAnnotationTool((cur) => (cur === 'laser' ? 'off' : 'laser'));
          break;
        case 'toggle_pen':
          setStageView('screen');
          setAnnotationTool((cur) => (cur === 'pen' ? 'off' : 'pen'));
          break;
        case 'toggle_record':
          void handleToggleRecording();
          break;
        case 'screenshot':
          void handleTakeScreenshot();
          break;
        case 'stage_screen':
          setStageView('screen');
          break;
        case 'stage_grid':
          setStageView('grid');
          break;
        case 'stage_spotlight':
          setStageView('spotlight');
          break;
        case 'toggle_hud':
          if (!isHost) setHudVisible((v) => !v);
          break;
        case 'toggle_fullscreen': {
          const el = stageRef.current;
          if (!el) break;
          if (document.fullscreenElement) {
            void document.exitFullscreen().catch(() => {});
          } else {
            void el.requestFullscreen?.().catch(() => {});
          }
          break;
        }
        case 'toggle_help':
          setShortcutsOpen((v) => !v);
          break;
        case 'escape':
          if (shortcutsOpen) setShortcutsOpen(false);
          else if (qrOpen) setQrOpen(false);
          else if (annotationTool !== 'off') setAnnotationTool('off');
          break;
      }
    };

    const onKeyUp = (event: KeyboardEvent) => {
      if (
        shouldHandlePttKey(event, 'up', {
          pttEnabled,
          remoteControlActive: remoteControlKeyCapture,
          modalOpen,
        })
      ) {
        event.preventDefault();
        handlePttPressChange(false);
      }
    };

    const onBlur = () => {
      if (pttEnabled) {
        handlePttPressChange(false);
      }
    };

    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('blur', onBlur);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keyup', onKeyUp);
      window.removeEventListener('blur', onBlur);
    };
  }, [
    isHost,
    pttEnabled,
    remoteControlKeyCapture,
    shortcutsOpen,
    qrOpen,
    annotationTool,
    hostMeetRef,
    rtcRef,
    stageRef,
    setStageView,
    setAnnotationTool,
    setHudVisible,
    setShortcutsOpen,
    setQrOpen,
    handlePttPressChange,
    handleToggleRecording,
    handleTakeScreenshot,
  ]);

  // Global panic-cut shortcut for BOTH Host and any sharing Member:
  // Ctrl+Alt+Shift+Backspace revokes all remote HID grants on this computer immediately.
  useEffect(() => {
    if (!isHost && !isMeSharing) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.ctrlKey && event.altKey && event.shiftKey && event.key === 'Backspace') {
        event.preventDefault();
        void handlePanicCut();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isHost, isMeSharing, handlePanicCut]);
}
