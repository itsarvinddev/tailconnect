import type { CursorShapeEvent, InputEvent } from '@tailconnect/protocol';
import type React from 'react';
import {
  type Dispatch,
  type RefObject,
  type SetStateAction,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import type { AnnotationTool } from '../../../lib/annotations';
import { api } from '../../../lib/api';
import {
  browserButtonToProtocol,
  browserKeyToHID,
  extractModifiers,
  isLocalMacOS,
  isMacOSName,
  isModifierHID,
  normalizePointerInViewport,
  normalizeWheelDelta,
  remapCrossOSKey,
} from '../../../lib/hid';
import { type MacControlLimit, shouldSendRemoteInput } from '../../../lib/hostServices';
import type { StageViewMode } from '../../../lib/meetLayout';
import {
  loadRemoteControlPrefs,
  type RemoteControlPrefs,
  subscribeRemoteControlPrefs,
} from '../../../lib/remotePrefs';
import type { TailConnectWebRTC } from '../../../lib/webrtc';
import {
  isEditableKeyboardTarget,
  isPanicCutShortcut,
  resolveDynamicCursorCSS,
} from '../sessionHelpers';

const HID_KEY_LEFT_META = 227;
const HID_KEY_RIGHT_META = 231;

export interface UseRemoteInputOptions {
  isHost: boolean;
  canControl: boolean;
  isSomeoneElseSharing: boolean;
  activeSharerId: string;
  activeRtcClient: TailConnectWebRTC | null;
  activeRtcConnected: boolean;
  stageView: StageViewMode;
  annotationTool: AnnotationTool;
  fitMode: 'fit' | 'native';
  modalOpen: boolean;
  hostControlLimit?: MacControlLimit;
  allowInput: (kind: InputEvent['kind']) => boolean;
  signInPaused: boolean;
  viewerRemoteHostOS?: string;
  remoteCursorShape: CursorShapeEvent | null;
  setRemoteCursorShape: Dispatch<SetStateAction<CursorShapeEvent | null>>;
  stageRef: RefObject<HTMLDivElement | null>;
  remoteVideoRef: RefObject<HTMLVideoElement | null>;
}

export function useRemoteInput({
  isHost,
  canControl,
  isSomeoneElseSharing,
  activeSharerId,
  activeRtcClient,
  activeRtcConnected,
  stageView,
  annotationTool,
  fitMode,
  modalOpen,
  hostControlLimit,
  allowInput,
  signInPaused,
  viewerRemoteHostOS,
  remoteCursorShape,
  setRemoteCursorShape,
  stageRef,
  remoteVideoRef,
}: UseRemoteInputOptions) {
  const [remotePrefs, setRemotePrefs] = useState<RemoteControlPrefs>(() =>
    loadRemoteControlPrefs(),
  );
  const [detectedRemoteOS, setDetectedRemoteOS] = useState<string>('');
  const lastMoveRef = useRef(0);
  const pressedRemoteKeysRef = useRef<Set<number>>(new Set());
  const remoteRectRef = useRef<DOMRect | null>(null);
  const hostControlLimitRef = useRef(hostControlLimit);
  hostControlLimitRef.current = hostControlLimit;
  const allowInputRef = useRef(allowInput);
  allowInputRef.current = allowInput;

  const sendHID = useCallback(
    (ev: InputEvent): boolean => {
      if (!canControl || !activeSharerId || !activeRtcClient) return false;
      if (ev.kind !== 'release_all' && !allowInputRef.current(ev.kind)) return false;
      if (!shouldSendRemoteInput(ev.kind, hostControlLimitRef.current)) return false;
      return activeRtcClient.sendPeerInput(activeSharerId, ev);
    },
    [canControl, activeSharerId, activeRtcClient],
  );

  useEffect(() => {
    if (!signInPaused) return;
    pressedRemoteKeysRef.current.clear();
    sendHID({ kind: 'release_all' });
  }, [signInPaused, sendHID]);

  useEffect(() => {
    const onBlur = () => {
      if (canControl && activeSharerId && activeRtcClient) {
        activeRtcClient.sendPeerInput(activeSharerId, { kind: 'release_all' });
      }
    };
    window.addEventListener('blur', onBlur);
    return () => window.removeEventListener('blur', onBlur);
  }, [canControl, activeSharerId, activeRtcClient]);

  useEffect(() => subscribeRemoteControlPrefs(setRemotePrefs), []);

  useEffect(() => {
    if (isHost || viewerRemoteHostOS) return;
    let cancelled = false;
    void api
      .getHealth()
      .then((h) => {
        if (!cancelled && h?.host_os) setDetectedRemoteOS(h.host_os);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [isHost, viewerRemoteHostOS]);

  useEffect(() => {
    if (!canControl || !activeRtcClient || !activeRtcConnected) return;
    activeRtcClient.setRemoteCursorVisible(remotePrefs.showHostCursor);
  }, [canControl, activeRtcClient, activeRtcConnected, remotePrefs.showHostCursor]);

  useEffect(() => {
    if (isHost || !activeRtcClient || !activeRtcConnected) return;
    activeRtcClient.sendStreamPreferences(remotePrefs);
  }, [isHost, activeRtcClient, activeRtcConnected, remotePrefs]);

  const localIsMac = useMemo(() => isLocalMacOS(), []);
  const effectiveRemoteOS = viewerRemoteHostOS || detectedRemoteOS;
  const shouldSwapCtrlCmd =
    remotePrefs.mapCrossOSModifiers &&
    Boolean(effectiveRemoteOS) &&
    localIsMac !== isMacOSName(effectiveRemoteOS);

  const fullKeyboardActive =
    canControl && stageView === 'screen' && annotationTool === 'off' && !modalOpen;

  const dispatchRemoteKey = useCallback(
    (rawHid: number, pressed: boolean, rawMods: string[]) => {
      if (!rawHid) return;
      const { hid, modifiers } = remapCrossOSKey(rawHid, rawMods, shouldSwapCtrlCmd);
      if (pressed) {
        if (sendHID({ kind: 'key_down', hid_code: hid, modifiers })) {
          pressedRemoteKeysRef.current.add(hid);
        }
      } else {
        if (pressedRemoteKeysRef.current.delete(hid)) {
          sendHID({ kind: 'key_up', hid_code: hid, modifiers });
        }
        // Browsers omit keyup for non-modifier keys pressed while Command is held, so release them when Meta lifts.
        if (rawHid === HID_KEY_LEFT_META || rawHid === HID_KEY_RIGHT_META) {
          for (const stuck of Array.from(pressedRemoteKeysRef.current)) {
            if (!isModifierHID(stuck)) {
              pressedRemoteKeysRef.current.delete(stuck);
              sendHID({ kind: 'key_up', hid_code: stuck, modifiers: [] });
            }
          }
        }
      }
    },
    [sendHID, shouldSwapCtrlCmd],
  );

  const releaseAllRemoteKeys = useCallback(() => {
    if (pressedRemoteKeysRef.current.size > 0) {
      for (const hid of Array.from(pressedRemoteKeysRef.current)) {
        sendHID({ kind: 'key_up', hid_code: hid, modifiers: [] });
      }
      pressedRemoteKeysRef.current.clear();
    }
    sendHID({ kind: 'release_all' });
  }, [sendHID]);

  useEffect(() => {
    const win = window as Window & {
      webkit?: {
        messageHandlers?: {
          remoteKeyboard?: { postMessage: (msg: { active: boolean }) => void };
        };
      };
      __tailconnectNativeKey?: (hid: number, pressed: boolean, mods: string[]) => void;
      __tailconnectNativeBlur?: () => void;
    };

    const postNativeKeyboardActive = (active: boolean) => {
      try {
        win.webkit?.messageHandlers?.remoteKeyboard?.postMessage({ active });
      } catch {}
    };

    if (!fullKeyboardActive) {
      postNativeKeyboardActive(false);
      return;
    }

    const syncNativeActive = () => {
      const editable = isEditableKeyboardTarget(document.activeElement);
      postNativeKeyboardActive(!editable);
    };
    syncNativeActive();

    win.__tailconnectNativeKey = (hid: number, pressed: boolean, mods: string[]) => {
      if (isEditableKeyboardTarget(document.activeElement)) return;
      dispatchRemoteKey(hid, pressed, Array.isArray(mods) ? mods : []);
    };
    win.__tailconnectNativeBlur = () => {
      releaseAllRemoteKeys();
    };

    const handleGlobalRemoteKey = (e: KeyboardEvent, pressed: boolean) => {
      if (isEditableKeyboardTarget(e.target) || isEditableKeyboardTarget(document.activeElement)) {
        return;
      }
      if (isPanicCutShortcut(e)) {
        return;
      }
      const hid = browserKeyToHID(e.code, e.key);
      if (!hid) {
        if (pressed && !e.ctrlKey && !e.metaKey && !e.altKey && e.key.length === 1) {
          e.preventDefault();
          e.stopPropagation();
          sendHID({ kind: 'type_text', text: e.key });
        }
        return;
      }
      e.preventDefault();
      e.stopPropagation();
      dispatchRemoteKey(hid, pressed, extractModifiers(e));
    };

    const onKeyDown = (e: KeyboardEvent) => handleGlobalRemoteKey(e, true);
    const onKeyUp = (e: KeyboardEvent) => handleGlobalRemoteKey(e, false);
    const onCompositionEnd = (e: CompositionEvent) => {
      if (isEditableKeyboardTarget(e.target) || isEditableKeyboardTarget(document.activeElement)) {
        return;
      }
      if (e.data) {
        sendHID({ kind: 'type_text', text: e.data });
      }
    };
    const onBlur = () => releaseAllRemoteKeys();
    const onVisibility = () => {
      if (document.hidden) releaseAllRemoteKeys();
    };
    const onFocusChange = () => {
      // document.activeElement updates after focusout dispatch completes, so defer to the next tick.
      window.setTimeout(syncNativeActive, 0);
    };

    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('keyup', onKeyUp, true);
    window.addEventListener('compositionend', onCompositionEnd, true);
    window.addEventListener('blur', onBlur);
    document.addEventListener('visibilitychange', onVisibility);
    document.addEventListener('focusin', onFocusChange, true);
    document.addEventListener('focusout', onFocusChange, true);

    const kb = (
      navigator as Navigator & {
        keyboard?: { lock?: (codes?: string[]) => Promise<void>; unlock?: () => void };
      }
    ).keyboard;
    const syncKeyboardLock = () => {
      if (!kb) return;
      if (document.fullscreenElement) {
        void kb.lock?.().catch(() => {});
      } else {
        kb.unlock?.();
      }
    };
    syncKeyboardLock();
    document.addEventListener('fullscreenchange', syncKeyboardLock);

    return () => {
      postNativeKeyboardActive(false);
      delete win.__tailconnectNativeKey;
      delete win.__tailconnectNativeBlur;
      releaseAllRemoteKeys();
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('keyup', onKeyUp, true);
      window.removeEventListener('compositionend', onCompositionEnd, true);
      window.removeEventListener('blur', onBlur);
      document.removeEventListener('visibilitychange', onVisibility);
      document.removeEventListener('focusin', onFocusChange, true);
      document.removeEventListener('focusout', onFocusChange, true);
      document.removeEventListener('fullscreenchange', syncKeyboardLock);
      kb?.unlock?.();
    };
  }, [fullKeyboardActive, dispatchRemoteKey, releaseAllRemoteKeys, sendHID]);

  const refreshRemoteRect = useCallback(() => {
    const el = remoteVideoRef.current ?? stageRef.current;
    remoteRectRef.current = el ? el.getBoundingClientRect() : null;
  }, [remoteVideoRef, stageRef]);

  useEffect(() => {
    if (!isSomeoneElseSharing) return;
    refreshRemoteRect();
    const vid = remoteVideoRef.current;
    const stage = stageRef.current;
    let ro: ResizeObserver | null = null;
    if (typeof ResizeObserver !== 'undefined') {
      ro = new ResizeObserver(refreshRemoteRect);
      if (vid) ro.observe(vid);
      if (stage) ro.observe(stage);
    }
    window.addEventListener('resize', refreshRemoteRect, { passive: true });
    window.addEventListener('scroll', refreshRemoteRect, { passive: true });
    return () => {
      ro?.disconnect();
      window.removeEventListener('resize', refreshRemoteRect);
      window.removeEventListener('scroll', refreshRemoteRect);
    };
  }, [isSomeoneElseSharing, refreshRemoteRect, remoteVideoRef, stageRef]);

  const pointerCoordsFromEvent = useCallback(
    (e: React.PointerEvent<HTMLDivElement>, forceMeasure = false) => {
      const vid = remoteVideoRef.current;
      if (forceMeasure || !remoteRectRef.current) {
        remoteRectRef.current = (vid ?? e.currentTarget).getBoundingClientRect();
      }
      const rect = remoteRectRef.current;
      return normalizePointerInViewport(
        e.clientX,
        e.clientY,
        rect,
        fitMode === 'fit' ? (vid?.videoWidth ?? 0) : 0,
        fitMode === 'fit' ? (vid?.videoHeight ?? 0) : 0,
      );
    },
    [remoteVideoRef, fitMode],
  );

  const handlePointerMove = useCallback(
    (e: React.PointerEvent<HTMLDivElement>) => {
      if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
      const now = performance.now();
      if (now - lastMoveRef.current < 16) return;
      lastMoveRef.current = now;
      const c = pointerCoordsFromEvent(e, false);
      sendHID({ kind: 'mouse_move', display_id: 'display-0', x: c.x, y: c.y });
    },
    [canControl, annotationTool, stageView, pointerCoordsFromEvent, sendHID],
  );

  const handlePointerButton = useCallback(
    (e: React.PointerEvent<HTMLDivElement>, pressed: boolean) => {
      if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
      if (pressed) {
        refreshRemoteRect();
        if (
          document.activeElement instanceof HTMLElement &&
          document.activeElement !== document.body
        ) {
          document.activeElement.blur();
        }
        try {
          e.currentTarget.setPointerCapture(e.pointerId);
        } catch {}
      } else {
        try {
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId);
          }
        } catch {}
      }
      const c = pointerCoordsFromEvent(e);
      sendHID({
        kind: 'mouse_button',
        display_id: 'display-0',
        x: c.x,
        y: c.y,
        button: browserButtonToProtocol(e.button),
        pressed,
        modifiers: extractModifiers(e),
      });
    },
    [canControl, annotationTool, stageView, refreshRemoteRect, pointerCoordsFromEvent, sendHID],
  );

  const handleWheel = useCallback(
    (e: React.WheelEvent<HTMLDivElement>) => {
      if (!canControl || annotationTool !== 'off' || stageView !== 'screen') return;
      const dx = normalizeWheelDelta(e.deltaX, e.deltaMode);
      const dy = normalizeWheelDelta(e.deltaY, e.deltaMode);
      if (dx === 0 && dy === 0) return;
      sendHID({
        kind: 'mouse_wheel',
        display_id: 'display-0',
        delta_x: dx,
        delta_y: dy,
      });
    },
    [canControl, annotationTool, stageView, sendHID],
  );

  useEffect(() => {
    if (annotationTool !== 'off' && canControl) {
      sendHID({ kind: 'release_all' });
    }
  }, [annotationTool, canControl, sendHID]);

  useEffect(() => {
    if (!canControl || !isSomeoneElseSharing) {
      setRemoteCursorShape(null);
    }
  }, [canControl, isSomeoneElseSharing, setRemoteCursorShape]);

  const activeRemoteCursorCSS =
    canControl && stageView === 'screen' && isSomeoneElseSharing && annotationTool === 'off'
      ? resolveDynamicCursorCSS(remoteCursorShape)
      : undefined;

  return {
    sendHID,
    handlePointerMove,
    handlePointerButton,
    handleWheel,
    activeRemoteCursorCSS,
    remoteHostOS: effectiveRemoteOS,
  };
}
