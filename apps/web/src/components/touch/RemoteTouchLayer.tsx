import type { InputEvent } from '@tailconnect/protocol';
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
  stageRef: React.RefObject<HTMLDivElement | null>;
  videoRef: React.RefObject<HTMLVideoElement | null>;
  enabled: boolean;
  send: (ev: InputEvent) => void;
  fitMode: 'fit' | 'native';
  platform?: HostPlatform;
  cursorShape?: string | null;
}

const TOUCH_PREF_KEY = 'tailconnect.touch';
const MODE_PREF_KEY = 'tailconnect.touchMode';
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
  } catch {}
}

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

function measureUntransformedRect(el: HTMLElement): DOMRect {
  const previous = el.style.transform;
  el.style.transform = 'none';
  const rect = el.getBoundingClientRect();
  el.style.transform = previous;
  return rect;
}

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

  const refreshBaseRect = useCallback(() => {
    const video = videoRef.current;
    if (!video) return;
    baseRectRef.current = measureUntransformedRect(video);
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

  useEffect(() => {
    if (!isTouch) return;
    const videoSurface = videoRef.current?.parentElement;
    if (!videoSurface) return;

    refreshBaseRect();

    const controller = new TouchController({
      send: emit,
      getContentRect: () => {
        const video = videoRef.current;
        if (!video) return videoSurface.getBoundingClientRect();
        return contentRect(video, fitModeRef.current, video.videoWidth, video.videoHeight);
      },
      getStageRect: () => videoSurface.getBoundingClientRect(),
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

    const previousTouchAction = videoSurface.style.touchAction;
    videoSurface.style.touchAction = 'none';

    videoSurface.addEventListener('touchstart', onTouchStart, { passive: false });
    videoSurface.addEventListener('touchmove', onTouchMove, { passive: false });
    videoSurface.addEventListener('touchend', onTouchEnd, { passive: false });
    videoSurface.addEventListener('touchcancel', onTouchCancel, { passive: false });
    videoSurface.addEventListener('pointerdown', suppressTouchPointer, true);
    videoSurface.addEventListener('pointermove', suppressTouchPointer, true);
    videoSurface.addEventListener('pointerup', suppressTouchPointer, true);
    videoSurface.addEventListener('pointercancel', suppressTouchPointer, true);
    videoSurface.addEventListener('pointermove', onMousePointer);
    window.addEventListener('blur', onWindowBlur);
    window.addEventListener('resize', onResize);
    window.addEventListener('orientationchange', onResize);

    const video = videoRef.current;
    video?.addEventListener('resize', onResize);
    const observer = new ResizeObserver(onResize);
    observer.observe(videoSurface);

    return () => {
      controller.dispose();
      controllerRef.current = null;
      videoSurface.style.touchAction = previousTouchAction;
      videoSurface.removeEventListener('touchstart', onTouchStart);
      videoSurface.removeEventListener('touchmove', onTouchMove);
      videoSurface.removeEventListener('touchend', onTouchEnd);
      videoSurface.removeEventListener('touchcancel', onTouchCancel);
      videoSurface.removeEventListener('pointerdown', suppressTouchPointer, true);
      videoSurface.removeEventListener('pointermove', suppressTouchPointer, true);
      videoSurface.removeEventListener('pointerup', suppressTouchPointer, true);
      videoSurface.removeEventListener('pointercancel', suppressTouchPointer, true);
      videoSurface.removeEventListener('pointermove', onMousePointer);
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

  useEffect(() => {
    if (previousFitModeRef.current === fitMode) return;
    previousFitModeRef.current = fitMode;
    refreshBaseRect();
    commitZoom(IDENTITY_ZOOM);
  }, [fitMode, refreshBaseRect, commitZoom]);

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
