export interface Point {
  x: number;
  y: number;
}

export interface ZoomState {
  scale: number;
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

export function toTransform(state: ZoomState): string {
  if (!isZoomed(state)) return 'translate3d(0px, 0px, 0px) scale(1)';
  return `translate3d(${state.tx.toFixed(2)}px, ${state.ty.toFixed(2)}px, 0px) scale(${state.scale.toFixed(4)})`;
}

export function zoomAt(
  state: ZoomState,
  nextScale: number,
  anchor: Point,
  target: Point,
  origin: Point,
): ZoomState {
  const scale = clampScale(nextScale);
  const base = state.scale > 0 ? state.scale : MIN_SCALE;
  const px = (anchor.x - origin.x - state.tx) / base;
  const py = (anchor.y - origin.y - state.ty) / base;
  return {
    scale,
    tx: target.x - origin.x - px * scale,
    ty: target.y - origin.y - py * scale,
  };
}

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

export function panBy(state: ZoomState, dx: number, dy: number): ZoomState {
  if (!isZoomed(state)) return state;
  return { scale: state.scale, tx: state.tx + dx, ty: state.ty + dy };
}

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

export function contentRect(
  el: HTMLElement,
  mode: 'fit' | 'native',
  videoWidth: number,
  videoHeight: number,
): DOMRect {
  const box = el.getBoundingClientRect();
  if (videoWidth <= 0 || videoHeight <= 0 || box.width <= 0 || box.height <= 0) return box;

  if (mode === 'native') {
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

export function toNormalizedPoint(point: Point, rect: DOMRect): Point {
  if (rect.width <= 0 || rect.height <= 0) return { x: 0, y: 0 };
  const x = (point.x - rect.left) / rect.width;
  const y = (point.y - rect.top) / rect.height;
  return {
    x: Math.min(1, Math.max(0, x)),
    y: Math.min(1, Math.max(0, y)),
  };
}
