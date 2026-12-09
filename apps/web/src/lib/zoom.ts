/**
 * Zoom + pan model for the remote-screen stage.
 *
 * The remote picture is a `<video>` element inside an `overflow-hidden` stage.
 * Zooming is expressed as a CSS transform on that element —
 * `translate3d(tx, ty, 0) scale(s)` with `transform-origin: center` — so the
 * browser compositor does the scaling and the decoder is never re-configured.
 *
 * All coordinates here are client-space pixels (what `getBoundingClientRect()`
 * and `Touch.clientX/Y` use), which keeps the math independent of layout.
 */

export interface Point {
  x: number;
  y: number;
}

export interface ZoomState {
  /** Uniform scale factor; 1 means "as laid out by CSS". */
  scale: number;
  /** Post-scale translation in client pixels. */
  tx: number;
  ty: number;
}

export const MIN_SCALE = 1;
export const MAX_SCALE = 6;

export const IDENTITY_ZOOM: ZoomState = { scale: 1, tx: 0, ty: 0 };

export function clampScale(scale: number): number {
  if (!Number.isFinite(scale)) return MIN_SCALE;
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale));
}

export function isZoomed(state: ZoomState): boolean {
  return state.scale > MIN_SCALE + 0.001;
}

/**
 * Applies a CSS transform string for the given state.
 * `will-change: transform` keeps the layer promoted so pinch-zoom never
 * triggers layout work.
 */
export function toTransform(state: ZoomState): string {
  if (!isZoomed(state)) return 'translate3d(0px, 0px, 0px) scale(1)';
  return `translate3d(${state.tx.toFixed(2)}px, ${state.ty.toFixed(2)}px, 0px) scale(${state.scale.toFixed(4)})`;
}

/**
 * Zooms to `nextScale` while keeping the element-space point currently under
 * `anchor` pinned to `target`. Pinch gestures pass the previous finger midpoint
 * as `anchor` and the current midpoint as `target`, which zooms *and* pans in
 * one step; a plain wheel/pinch zoom passes the same point for both.
 *
 * @param origin client-space position of the element's transform origin
 *               (its untransformed centre).
 */
export function zoomAt(
  state: ZoomState,
  nextScale: number,
  anchor: Point,
  target: Point,
  origin: Point,
): ZoomState {
  const scale = clampScale(nextScale);
  const base = state.scale > 0 ? state.scale : MIN_SCALE;
  // Element-space offset of the anchored point, relative to the transform origin.
  const px = (anchor.x - origin.x - state.tx) / base;
  const py = (anchor.y - origin.y - state.ty) / base;
  return {
    scale,
    tx: target.x - origin.x - px * scale,
    ty: target.y - origin.y - py * scale,
  };
}

/**
 * Keeps the zoomed picture covering the stage: it may never be dragged far
 * enough to expose empty stage, and when it is smaller than the stage (or not
 * zoomed at all) it is re-centred.
 *
 * @param stage  client rect of the clipping stage
 * @param box    client rect of the element *before* any transform is applied
 */
export function clampPan(state: ZoomState, stage: DOMRect, box: DOMRect): ZoomState {
  if (!isZoomed(state)) return { scale: state.scale, tx: 0, ty: 0 };

  const scaledW = box.width * state.scale;
  const scaledH = box.height * state.scale;
  const boxCenterX = box.left + box.width / 2;
  const boxCenterY = box.top + box.height / 2;
  const stageCenterX = stage.left + stage.width / 2;
  const stageCenterY = stage.top + stage.height / 2;

  const clampAxis = (
    current: number,
    boxCenter: number,
    stageCenter: number,
    scaled: number,
    stageSize: number,
  ): number => {
    if (scaled <= stageSize) {
      // Picture is narrower than the stage on this axis — centre it.
      return stageCenter - boxCenter;
    }
    const center = boxCenter + current;
    const minCenter = stageCenter + stageSize / 2 - scaled / 2;
    const maxCenter = stageCenter - stageSize / 2 + scaled / 2;
    return Math.min(maxCenter, Math.max(minCenter, center)) - boxCenter;
  };

  return {
    scale: state.scale,
    tx: clampAxis(state.tx, boxCenterX, stageCenterX, scaledW, stage.width),
    ty: clampAxis(state.ty, boxCenterY, stageCenterY, scaledH, stage.height),
  };
}

/** Pans by a client-space delta, before clamping. */
export function panBy(state: ZoomState, dx: number, dy: number): ZoomState {
  if (!isZoomed(state)) return state;
  return { scale: state.scale, tx: state.tx + dx, ty: state.ty + dy };
}

/**
 * Builds a DOMRect-shaped object without depending on the `DOMRect`
 * constructor, so the math stays usable outside a browser (tests, workers).
 */
function makeRect(left: number, top: number, width: number, height: number): DOMRect {
  return {
    left,
    top,
    width,
    height,
    right: left + width,
    bottom: top + height,
    x: left,
    y: top,
    toJSON: () => ({ left, top, width, height }),
  } as DOMRect;
}

/**
 * Client-space rect of the picture actually painted inside `el`.
 *
 * With `object-contain` the browser letterboxes the video inside the element
 * box; with `object-none` it paints at intrinsic size, centred and overflowing.
 * `el.getBoundingClientRect()` already accounts for any zoom transform, so the
 * same math works zoomed and unzoomed.
 */
export function contentRect(
  el: HTMLElement,
  mode: 'fit' | 'native',
  videoWidth: number,
  videoHeight: number,
): DOMRect {
  const box = el.getBoundingClientRect();
  if (videoWidth <= 0 || videoHeight <= 0 || box.width <= 0 || box.height <= 0) return box;

  if (mode === 'native') {
    // Intrinsic size, scaled by whatever transform is currently applied.
    const scale = box.width / (el.offsetWidth || box.width);
    const width = videoWidth * (scale || 1);
    const height = videoHeight * (scale || 1);
    return makeRect(
      box.left + (box.width - width) / 2,
      box.top + (box.height - height) / 2,
      width,
      height,
    );
  }

  const videoAspect = videoWidth / videoHeight;
  const boxAspect = box.width / box.height;
  if (videoAspect > boxAspect) {
    const height = box.width / videoAspect;
    return makeRect(box.left, box.top + (box.height - height) / 2, box.width, height);
  }
  const width = box.height * videoAspect;
  return makeRect(box.left + (box.width - width) / 2, box.top, width, box.height);
}

/** Maps a client point to normalized [0, 1] remote coordinates, clamped. */
export function toNormalizedPoint(point: Point, rect: DOMRect): Point {
  if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 };
  const x = (point.x - rect.left) / rect.width;
  const y = (point.y - rect.top) / rect.height;
  return {
    x: Math.min(1, Math.max(0, x)),
    y: Math.min(1, Math.max(0, y)),
  };
}
