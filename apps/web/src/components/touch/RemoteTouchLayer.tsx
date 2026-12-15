import type { InputEvent } from '@tailassist/protocol';
import { Keyboard } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { browserKeyToHID } from '../../lib/hid';
import { t } from '../../lib/i18n';
import { TouchController, type TouchCursorState, type TouchMode } from '../../lib/touch';
import {
  clampPan,
  contentRect,
  IDENTITY_ZOOM,
  isZoomed,
  panBy,
  toTransform,
  type ZoomState,
  zoomAt,
} from '../../lib/zoom';
import { Button } from '../ui/Button';
import { type HostPlatform, KeyBar, MODIFIER_CODE, type ModifierId } from './KeyBar';
import { MouseDock } from './MouseDock';
import { TouchCursor } from './TouchCursor';

export interface RemoteTouchLayerProps {
  /** The clipping stage element that owns the remote `<video>`. */
  stageRef: React.RefObject<HTMLDivElement | null>;
  /** The remote `<video>` element; zoom is applied as a CSS transform on it. */
  videoRef: React.RefObject<HTMLVideoElement | null>;
  /** True when the host has granted remote input control. */
  enabled: boolean;
  /** Sends a HID event to the host. */
  send: (ev: InputEvent) => void;
  /** How the video is laid out; changing it resets any zoom. */
  fitMode: 'fit' | 'native';
  /** Host OS, used for modifier glyphs and shortcut labels. */
  platform?: HostPlatform;
  /** Host cursor shape name reported by the host, if any. */
  cursorShape?: string | null;
}

const TOUCH_PREF_KEY = 'tailassist.touch';
const MODE_PREF_KEY = 'tailassist.touchMode';
const TEXT_CHUNK = 1024;

function readPref(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

function writePref(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value);
  } catch {
    // Storage can be unavailable (private mode, sandboxed iframe).
  }
}

/** Touch UI is enabled on coarse-pointer devices, or forced via localStorage. */
function detectTouchDevice(): boolean {
  const pref = readPref(TOUCH_PREF_KEY);
  if (pref === 'on') return true;
  if (pref === 'off') return false;
  return window.matchMedia?.('(pointer: coarse)').matches ?? false;
}

function isTouchUiTarget(target: EventTarget | null): boolean {
  const el = target as Element | null;
  return Boolean(el?.closest?.('[data-touch-ui]'));
}

function codeForChar(char: string): string {
  if (char === ' ') return 'Space';
  if (/^[a-zA-Z]$/.test(char)) return `Key${char.toUpperCase()}`;
  if (/^[0-9]$/.test(char)) return `Digit${char}`;
  return '';
}

/**
 * Adds touch control to the remote-screen stage: a local cursor with trackpad /
 * direct modes, pinch-zoom and pan, a virtual mouse dock, and an on-screen key
 * bar with latching modifiers.
 *
 * The layer owns no picture of its own — it listens on the stage element the
 * desktop pointer handlers already use, and suppresses those handlers for
 * `pointerType === 'touch'` so a finger never produces two pointer streams.
 */
export function RemoteTouchLayer({
  stageRef,
  videoRef,
  enabled,
  send,
  fitMode,
  platform = 'unknown',
  cursorShape = null,
}: RemoteTouchLayerProps) {
  const [isTouch, setIsTouch] = useState<boolean>(() => detectTouchDevice());

  // Re-evaluate when the primary pointer changes (tablet + keyboard/trackpad)
  // or when the preference is changed in another tab.
  useEffect(() => {
    const media = window.matchMedia?.('(pointer: coarse)');
    const recheck = () => setIsTouch(detectTouchDevice());
    media?.addEventListener?.('change', recheck);
    window.addEventListener('storage', recheck);
    return () => {
      media?.removeEventListener?.('change', recheck);
      window.removeEventListener('storage', recheck);
    };
  }, []);

  const [mode, setMode] = useState<TouchMode>(() =>
    readPref(MODE_PREF_KEY) === 'direct' ? 'direct' : 'trackpad',
  );
  const [cursor, setCursor] = useState<TouchCursorState>({ x: 0.5, y: 0.5, pressed: false });
  const [cursorVisible, setCursorVisible] = useState(true);
  const [cursorPx, setCursorPx] = useState({ left: 0, top: 0 });
  const [zoom, setZoom] = useState<ZoomState>(IDENTITY_ZOOM);
  const [modifiers, setModifiers] = useState<ModifierId[]>([]);
  const [keysVisible, setKeysVisible] = useState(false);

  const controllerRef = useRef<TouchController | null>(null);
  const zoomRef = useRef<ZoomState>(IDENTITY_ZOOM);
  const baseRectRef = useRef<DOMRect | null>(null);
  const cursorRef = useRef<TouchCursorState>(cursor);
  const enabledRef = useRef(enabled);
  const sendRef = useRef(send);
  const modifiersRef = useRef<ModifierId[]>([]);
  const modeRef = useRef(mode);
  const fitModeRef = useRef(fitMode);
  const previousFitModeRef = useRef(fitMode);
  const imeRef = useRef<HTMLTextAreaElement | null>(null);
  const controlsRef = useRef<HTMLDivElement | null>(null);

  enabledRef.current = enabled;
  sendRef.current = send;
  modifiersRef.current = modifiers;
  modeRef.current = mode;
  fitModeRef.current = fitMode;

  const emit = useCallback((ev: InputEvent) => {
    if (!enabledRef.current) return;
    sendRef.current(ev);
  }, []);

  /** Re-projects the normalized cursor onto the (possibly zoomed) picture. */
  const syncCursorPx = useCallback(() => {
    const stage = stageRef.current;
    const video = videoRef.current;
    if (!stage || !video) return;
    const stageRect = stage.getBoundingClientRect();
    const rect = contentRect(video, fitModeRef.current, video.videoWidth, video.videoHeight);
    const current = cursorRef.current;
    setCursorPx({
      left: rect.left + current.x * rect.width - stageRect.left,
      top: rect.top + current.y * rect.height - stageRect.top,
    });
  }, [stageRef, videoRef]);

  /** Caches the video's untransformed rect — the transform never changes layout. */
  const refreshBaseRect = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    const previous = video.style.transform;
    video.style.transform = 'none';
    baseRectRef.current = video.getBoundingClientRect();
    video.style.transform = previous;
  }, [videoRef]);

  const commitZoom = useCallback(
    (next: ZoomState) => {
      const video = videoRef.current;
      const stage = video?.parentElement;
      const base = baseRectRef.current;
      if (!stage || !video || !base) return;
      const clamped = clampPan(next, stage.getBoundingClientRect(), base);
      zoomRef.current = clamped;
      video.style.transform = toTransform(clamped);
      video.style.willChange = isZoomed(clamped) ? 'transform' : '';
      setZoom(clamped);
      syncCursorPx();
    },
    [videoRef, syncCursorPx],
  );

  // The modifier bar and translated zoom controls can add rows. Keep
  // actionable notices below the actual touch controls, even after rotation.
  useEffect(() => {
    const controls = controlsRef.current;
    const stage = stageRef.current;
    if (!isTouch || !stage || !controls) return;
    const observer = new ResizeObserver(() => {
      stage.style.setProperty('--touch-tools-height', `${controls.offsetHeight}px`);
    });
    observer.observe(controls);
    return () => {
      observer.disconnect();
      stage.style.removeProperty('--touch-tools-height');
    };
  }, [isTouch, stageRef]);

  // Only the video surface accepts remote gestures. Its parent session can
  // also contain a fixed local toolbar and the empty space around it.
  useEffect(() => {
    if (!isTouch) return;
    const stage = videoRef.current?.parentElement;
    if (!stage) return;

    refreshBaseRect();

    const controller = new TouchController({
      send: emit,
      getContentRect: () => {
        const video = videoRef.current;
        if (!video) return stage.getBoundingClientRect();
        return contentRect(video, fitModeRef.current, video.videoWidth, video.videoHeight);
      },
      getStageRect: () => stage.getBoundingClientRect(),
      getScale: () => zoomRef.current.scale,
      onZoom: (factor, anchor, target) => {
        const base = baseRectRef.current;
        if (!base) return;
        const origin = { x: base.left + base.width / 2, y: base.top + base.height / 2 };
        commitZoom(zoomAt(zoomRef.current, zoomRef.current.scale * factor, anchor, target, origin));
      },
      onPan: (dx, dy) => commitZoom(panBy(zoomRef.current, dx, dy)),
      onCursor: (next) => {
        cursorRef.current = next;
        setCursor(next);
        syncCursorPx();
      },
      getModifiers: () => modifiersRef.current,
      getHostSize: () => {
        const video = videoRef.current;
        return video ? { width: video.videoWidth, height: video.videoHeight } : null;
      },
      mode: modeRef.current,
    });
    controllerRef.current = controller;

    const onTouchStart = (event: TouchEvent) => {
      if (isTouchUiTarget(event.target)) return;
      event.preventDefault();
      setCursorVisible(true);
      controller.handleTouchStart(event);
    };
    const onTouchMove = (event: TouchEvent) => {
      if (isTouchUiTarget(event.target)) return;
      event.preventDefault();
      controller.handleTouchMove(event);
    };
    const onTouchEnd = (event: TouchEvent) => {
      if (isTouchUiTarget(event.target)) return;
      event.preventDefault();
      controller.handleTouchEnd(event);
    };
    const onTouchCancel = (event: TouchEvent) => {
      if (isTouchUiTarget(event.target)) return;
      controller.handleTouchCancel();
    };

    // The stage's desktop pointer handlers must not also fire for fingers.
    const suppressTouchPointer = (event: PointerEvent) => {
      if (event.pointerType !== 'touch' || isTouchUiTarget(event.target)) return;
      event.stopPropagation();
    };
    const onMousePointer = (event: PointerEvent) => {
      if (event.pointerType === 'mouse') setCursorVisible(false);
    };
    const onWindowBlur = () => controller.releaseAll();
    const onResize = () => {
      refreshBaseRect();
      commitZoom(zoomRef.current);
      syncCursorPx();
    };

    const previousTouchAction = stage.style.touchAction;
    stage.style.touchAction = 'none';

    stage.addEventListener('touchstart', onTouchStart, { passive: false });
    stage.addEventListener('touchmove', onTouchMove, { passive: false });
    stage.addEventListener('touchend', onTouchEnd, { passive: false });
    stage.addEventListener('touchcancel', onTouchCancel, { passive: false });
    stage.addEventListener('pointerdown', suppressTouchPointer, true);
    stage.addEventListener('pointermove', suppressTouchPointer, true);
    stage.addEventListener('pointerup', suppressTouchPointer, true);
    stage.addEventListener('pointercancel', suppressTouchPointer, true);
    stage.addEventListener('pointermove', onMousePointer);
    window.addEventListener('blur', onWindowBlur);
    window.addEventListener('resize', onResize);
    window.addEventListener('orientationchange', onResize);

    const video = videoRef.current;
    video?.addEventListener('resize', onResize);
    const observer = new ResizeObserver(onResize);
    observer.observe(stage);

    return () => {
      controller.dispose();
      controllerRef.current = null;
      stage.style.touchAction = previousTouchAction;
      stage.removeEventListener('touchstart', onTouchStart);
      stage.removeEventListener('touchmove', onTouchMove);
      stage.removeEventListener('touchend', onTouchEnd);
      stage.removeEventListener('touchcancel', onTouchCancel);
      stage.removeEventListener('pointerdown', suppressTouchPointer, true);
      stage.removeEventListener('pointermove', suppressTouchPointer, true);
      stage.removeEventListener('pointerup', suppressTouchPointer, true);
      stage.removeEventListener('pointercancel', suppressTouchPointer, true);
      stage.removeEventListener('pointermove', onMousePointer);
      window.removeEventListener('blur', onWindowBlur);
      window.removeEventListener('resize', onResize);
      window.removeEventListener('orientationchange', onResize);
      video?.removeEventListener('resize', onResize);
      observer.disconnect();

      const el = videoRef.current;
      if (el) {
        el.style.transform = '';
        el.style.willChange = '';
      }
      zoomRef.current = IDENTITY_ZOOM;
      setZoom(IDENTITY_ZOOM);
    };
  }, [isTouch, videoRef, emit, commitZoom, refreshBaseRect, syncCursorPx]);

  useEffect(() => {
    controllerRef.current?.setMode(mode);
  }, [mode]);

  // Re-measure and drop any zoom when the layout mode changes.
  useEffect(() => {
    if (previousFitModeRef.current === fitMode) return;
    previousFitModeRef.current = fitMode;
    refreshBaseRect();
    commitZoom(IDENTITY_ZOOM);
  }, [fitMode, refreshBaseRect, commitZoom]);

  // Drop every held key/button the moment control is revoked.
  useEffect(() => {
    if (enabled) return;
    controllerRef.current?.releaseAll();
    setModifiers([]);
  }, [enabled]);

  const tapKey = useCallback(
    (code: string, mods: ModifierId[]) => {
      const hid = browserKeyToHID(code);
      if (!hid) return;
      const modCodes = mods.map((mod) => MODIFIER_CODE[mod]);
      const names = mods as string[];
      for (const modCode of modCodes) {
        emit({ kind: 'key_down', hid_code: browserKeyToHID(modCode), modifiers: names });
      }
      emit({ kind: 'key_down', hid_code: hid, modifiers: names });
      emit({ kind: 'key_up', hid_code: hid, modifiers: names });
      for (const modCode of [...modCodes].reverse()) {
        emit({ kind: 'key_up', hid_code: browserKeyToHID(modCode), modifiers: names });
      }
      setModifiers([]);
    },
    [emit],
  );

  const sendText = useCallback(
    (text: string) => {
      for (let i = 0; i < text.length; i += TEXT_CHUNK) {
        emit({ kind: 'type_text', text: text.slice(i, i + TEXT_CHUNK) });
      }
    },
    [emit],
  );

  const handleImeInput = (event: React.FormEvent<HTMLTextAreaElement>) => {
    const el = event.currentTarget;
    const value = el.value;
    if (!value) return;
    el.value = '';
    if (modifiers.length > 0 && value.length === 1) {
      const code = codeForChar(value);
      if (code) {
        tapKey(code, modifiers);
        return;
      }
    }
    sendText(value);
  };

  const handleImeKeyDown = (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.nativeEvent.isComposing) return;
    if (event.key === 'Enter' || event.key === 'Backspace' || event.key === 'Delete') {
      event.preventDefault();
      tapKey(event.key, modifiers);
    }
  };

  if (!isTouch) return null;

  const cursorSize = 22 + 14 * Math.min(2, (zoom.scale - 1) / 2);

  return (
    <>
      <TouchCursor
        left={cursorPx.left}
        top={cursorPx.top}
        size={cursorSize}
        pressed={cursor.pressed}
        visible={enabled && cursorVisible}
        shape={cursorShape}
      />

      <div
        ref={controlsRef}
        data-touch-ui
        data-chrome
        className="touch-mode pointer-events-none absolute inset-x-2 z-30 flex flex-wrap items-start gap-1.5 [&>*]:pointer-events-auto"
      >
        {enabled && (
          <MouseDock
            onPress={(button, pressed) => controllerRef.current?.press(button, pressed)}
            onScroll={(dx, dy) => controllerRef.current?.scroll(dx, dy)}
            onMiddleClick={() => controllerRef.current?.click('middle')}
          />
        )}

        {enabled && !keysVisible && (
          <Button
            data-touch-ui="true"
            aria-label={t('touch.keys.keyboard')}
            onPointerDown={(event) => {
              event.preventDefault();
              setKeysVisible(true);
            }}
            iconOnly
            className="ta-glass mt-1 size-11!"
          >
            <Keyboard className="h-4 w-4" aria-hidden="true" />
          </Button>
        )}

        <div className="ml-auto flex min-w-0 max-w-full flex-wrap justify-end gap-1.5">
          {isZoomed(zoom) && (
            <Button
              onPointerDown={(event) => {
                event.preventDefault();
                commitZoom(IDENTITY_ZOOM);
              }}
              className="ta-glass min-h-11 max-w-full h-auto! px-2! py-1 whitespace-normal! [overflow-wrap:anywhere] tabular-nums"
            >
              {Math.round(zoom.scale * 100)}% · {t('session.zoomReset')}
            </Button>
          )}
          <Button
            aria-label={`${t(mode === 'trackpad' ? 'touch.mode.trackpad' : 'touch.mode.direct')} · ${t('touch.mode.toggle')}`}
            onPointerDown={(event) => {
              event.preventDefault();
              setMode((current) => {
                const next: TouchMode = current === 'trackpad' ? 'direct' : 'trackpad';
                writePref(MODE_PREF_KEY, next);
                return next;
              });
            }}
            className="ta-glass min-h-11 max-w-full h-auto! px-2! py-1 whitespace-normal! [overflow-wrap:anywhere]"
          >
            {mode === 'trackpad' ? t('touch.mode.trackpad') : t('touch.mode.direct')}
          </Button>
        </div>

        {enabled && keysVisible && (
          <KeyBar
            modifiers={modifiers}
            onToggleModifier={(mod) =>
              setModifiers((current) =>
                current.includes(mod) ? current.filter((m) => m !== mod) : [...current, mod],
              )
            }
            onKeyTap={tapKey}
            onShowKeyboard={() => imeRef.current?.focus({ preventScroll: true })}
            onHide={() => {
              setKeysVisible(false);
              imeRef.current?.blur();
            }}
            platform={platform}
          />
        )}
      </div>
      <textarea
        ref={imeRef}
        data-touch-ui="true"
        aria-label={t('touch.keys.keyboard')}
        autoCapitalize="off"
        autoComplete="off"
        autoCorrect="off"
        spellCheck={false}
        onInput={handleImeInput}
        onKeyDown={handleImeKeyDown}
        className="pointer-events-none absolute h-px w-px opacity-0"
      />
    </>
  );
}
