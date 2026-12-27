import { type Dispatch, type RefObject, type SetStateAction, useEffect } from 'react';
import type { AnnotationTool } from '../../../lib/annotations';
import { shouldHandlePttKey } from '../../../lib/audio/ptt';
import type { StageViewMode } from '../../../lib/meetLayout';
import { resolveSessionShortcut } from '../../../lib/shortcuts';
import type { TailConnectWebRTC } from '../../../lib/webrtc';
import { isPanicCutShortcut } from '../sessionHelpers';

export interface UseSessionShortcutsOptions {
  isHost: boolean;
  isMeSharing: boolean;
  pttEnabled: boolean;
  remoteControlKeyCapture: boolean;
  shortcutsOpen: boolean;
  qrOpen: boolean;
  annotationTool: AnnotationTool;
  hostMeetRef: RefObject<TailConnectWebRTC | null>;
  rtcRef: RefObject<TailConnectWebRTC | null>;
  toggleFullscreen: () => void;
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
  toggleFullscreen,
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
  useEffect(() => {
    const modalOpen = shortcutsOpen || qrOpen;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.target instanceof Element && event.target.closest('dialog')) return;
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
          setHudVisible((v) => !v);
          break;
        case 'toggle_fullscreen':
          toggleFullscreen();
          break;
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
    toggleFullscreen,
    setStageView,
    setAnnotationTool,
    setHudVisible,
    setShortcutsOpen,
    setQrOpen,
    handlePttPressChange,
    handleToggleRecording,
    handleTakeScreenshot,
  ]);

  useEffect(() => {
    if (!isHost && !isMeSharing) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (isPanicCutShortcut(event)) {
        event.preventDefault();
        void handlePanicCut();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isHost, isMeSharing, handlePanicCut]);
}
