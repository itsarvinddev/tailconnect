import { type RefObject, useCallback, useEffect, useLayoutEffect, useRef } from 'react';

export function nearControls(y: number, height: number, controlling = false) {
  const edge = controlling ? 3 : Math.min(40, height * 0.08);
  return y <= edge || y >= height - edge;
}

// Hovering the remote desktop must not keep the controls over the picture.
// Use edge reveal in fullscreen and at native resolution. Keep pointer motion out of React.
export function useSessionChrome(
  stage: RefObject<HTMLElement | null>,
  enabled: boolean,
  dismiss: (() => void) | null,
  edgeReveal: boolean,
  controlling = false,
) {
  const revealRef = useRef<() => void>(() => {});
  const hide = useCallback(() => {
    const root = stage.current;
    if (!root || !enabled) return;
    const focused = document.activeElement;
    if (
      focused instanceof HTMLElement &&
      root.contains(focused) &&
      focused.closest('[data-chrome]')
    )
      focused.blur();
    root.setAttribute('data-idle', '');
  }, [stage, enabled]);
  const reveal = useCallback(() => revealRef.current(), []);

  useLayoutEffect(() => {
    const root = stage.current;
    if (!root || !enabled) return;
    let timer: number | undefined;
    const cancel = () => {
      window.clearTimeout(timer);
      timer = undefined;
    };
    const schedule = () => {
      cancel();
      timer = window.setTimeout(
        () => {
          timer = undefined;
          if (
            !root.querySelector(
              '[data-chrome] :focus-visible, [data-chrome]:focus-visible, [data-chrome]:active',
            )
          )
            hide();
        },
        edgeReveal ? 2400 : 3200,
      );
    };
    const show = () => {
      cancel();
      root.removeAttribute('data-idle');
    };
    const revealBriefly = () => {
      show();
      schedule();
    };
    revealRef.current = revealBriefly;
    const move = (e: PointerEvent) => {
      if (e.pointerType === 'touch' || e.buttons) return;
      if (e.target instanceof Element && e.target.closest('[data-chrome]')) {
        show();
        return;
      }
      if (!edgeReveal) {
        if (e.target instanceof HTMLVideoElement) revealBriefly();
        else show();
        return;
      }
      if (root.hasAttribute('data-idle')) {
        const bounds = root.getBoundingClientRect();
        if (nearControls(e.clientY - bounds.top, bounds.height, controlling)) revealBriefly();
      } else if (timer === undefined) schedule();
    };
    const tap = (e: PointerEvent) => {
      if (
        e.pointerType !== 'touch' ||
        !(e.target instanceof Element) ||
        e.target.closest('[data-touch-ui]')
      )
        return;
      if (!edgeReveal && !(e.target instanceof HTMLVideoElement)) return;
      if (root.hasAttribute('data-idle')) revealBriefly();
      else hide();
    };
    const leave = () => {
      if (edgeReveal) schedule();
      else show();
    };
    const focus = (event: FocusEvent) => {
      if (event.target instanceof Element && event.target.closest('[data-chrome]')) revealBriefly();
    };
    if (edgeReveal) {
      if (root.querySelector('[data-chrome] :focus-visible')) schedule();
      else hide();
    }
    root.addEventListener('pointermove', move, true);
    root.addEventListener('pointerdown', tap, true);
    root.addEventListener('pointerleave', leave);
    root.addEventListener('focusin', focus);
    return () => {
      show();
      revealRef.current = () => {};
      root.removeEventListener('pointermove', move, true);
      root.removeEventListener('pointerdown', tap, true);
      root.removeEventListener('pointerleave', leave);
      root.removeEventListener('focusin', focus);
    };
  }, [stage, enabled, edgeReveal, controlling, hide]);
  useEffect(() => {
    if (!dismiss) return;
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Escape') dismiss();
    };
    return () => window.removeEventListener('keydown', key, true);
  }, [dismiss]);
  return { hide, reveal };
}
