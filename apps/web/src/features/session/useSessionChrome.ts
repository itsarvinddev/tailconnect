import { type RefObject, useEffect } from 'react';

// Keep pointer traffic off the React render path and leave input capture to the stage.
export function useSessionChrome(
  stage: RefObject<HTMLElement | null>,
  enabled: boolean,
  dismiss: (() => void) | null,
) {
  useEffect(() => {
    const root = stage.current;
    if (!root || !enabled) return;
    const reduced = window.matchMedia('(prefers-reduced-motion: reduce)');
    const coarse = window.matchMedia('(pointer: coarse)');
    let timer: number | undefined;
    const show = () => {
      window.clearTimeout(timer);
      root.removeAttribute('data-idle');
    };
    const overVideo = (e: PointerEvent) => e.target instanceof HTMLVideoElement;
    const hide = () => {
      if (!reduced.matches && !root.querySelector('[data-touch-ui]:focus-within'))
        root.setAttribute('data-idle', '');
    };
    const move = (e: PointerEvent) => {
      if (e.pointerType === 'touch') return;
      show();
      if (overVideo(e) && !coarse.matches && !reduced.matches)
        timer = window.setTimeout(hide, 3200);
    };
    const tap = (e: PointerEvent) => {
      if (e.pointerType !== 'touch' || !overVideo(e)) return;
      if (root.hasAttribute('data-idle')) show();
      else hide();
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Tab') show();
    };
    root.addEventListener('pointermove', move, true);
    root.addEventListener('pointerdown', tap, true);
    root.addEventListener('pointerleave', show);
    root.addEventListener('focusin', show);
    reduced.addEventListener('change', show);
    window.addEventListener('keydown', key, true);
    return () => {
      show();
      root.removeEventListener('pointermove', move, true);
      root.removeEventListener('pointerdown', tap, true);
      root.removeEventListener('pointerleave', show);
      root.removeEventListener('focusin', show);
      reduced.removeEventListener('change', show);
      window.removeEventListener('keydown', key, true);
    };
  }, [stage, enabled]);
  useEffect(() => {
    if (!dismiss) return;
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Escape') dismiss();
    };
    window.addEventListener('keydown', key, true);
    return () => window.removeEventListener('keydown', key, true);
  }, [dismiss]);
}
