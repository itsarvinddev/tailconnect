import { type CursorShapeName, normalizeCursorShape } from '@tailassist/protocol';

/** Drawings the touch cursor can render; every other host shape uses the arrow. */
export type TouchCursorDrawing =
  | 'arrow'
  | 'ibeam'
  | 'hand'
  | 'resize-ew'
  | 'resize-ns'
  | 'resize-nesw'
  | 'resize-nwse'
  | 'crosshair'
  | 'grab'
  | 'grabbing'
  | 'not-allowed'
  | 'wait'
  | 'move';

export interface TouchCursorShape {
  drawing: TouchCursorDrawing;
  /** Hot spot in the drawing's 24×24 viewBox: where clicks land. */
  hotX: number;
  hotY: number;
}

export const TOUCH_CURSOR_VIEWBOX = 24;

const ARROW: TouchCursorShape = { drawing: 'arrow', hotX: 4, hotY: 2 };

function centred(drawing: TouchCursorDrawing): TouchCursorShape {
  return { drawing, hotX: 12, hotY: 12 };
}

const SHAPES: Partial<Record<CursorShapeName, TouchCursorShape>> = {
  text: centred('ibeam'),
  // Tip of the raised index finger.
  pointer: { drawing: 'hand', hotX: 11.6, hotY: 1.4 },
  'ew-resize': centred('resize-ew'),
  'col-resize': centred('resize-ew'),
  'ns-resize': centred('resize-ns'),
  'row-resize': centred('resize-ns'),
  'nesw-resize': centred('resize-nesw'),
  'nwse-resize': centred('resize-nwse'),
  crosshair: centred('crosshair'),
  grab: centred('grab'),
  grabbing: centred('grabbing'),
  'not-allowed': centred('not-allowed'),
  wait: centred('wait'),
  progress: centred('wait'),
  move: centred('move'),
};

/** Maps a host cursor name to a drawing and hot spot; unknown names get the arrow. */
export function touchCursorShape(name: unknown): TouchCursorShape {
  return SHAPES[normalizeCursorShape(name)] ?? ARROW;
}
