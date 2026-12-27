import { describe, expect, test } from 'bun:test';
import { CURSOR_SHAPE_NAMES, normalizeCursorShape } from '@tailconnect/protocol';
import { TOUCH_CURSOR_VIEWBOX, touchCursorShape } from './touchCursorShapes';

describe('touchCursorShape', () => {
  test('maps the required shapes to their drawings and hot spots', () => {
    expect(touchCursorShape('default')).toEqual({ drawing: 'arrow', hotX: 4, hotY: 2 });
    expect(touchCursorShape('text')).toEqual({ drawing: 'ibeam', hotX: 12, hotY: 12 });
    expect(touchCursorShape('pointer')).toEqual({ drawing: 'hand', hotX: 11.6, hotY: 1.4 });
    expect(touchCursorShape('ew-resize').drawing).toBe('resize-ew');
    expect(touchCursorShape('col-resize').drawing).toBe('resize-ew');
    expect(touchCursorShape('ns-resize').drawing).toBe('resize-ns');
    expect(touchCursorShape('row-resize').drawing).toBe('resize-ns');
    expect(touchCursorShape('nesw-resize').drawing).toBe('resize-nesw');
    expect(touchCursorShape('nwse-resize').drawing).toBe('resize-nwse');
    expect(touchCursorShape('crosshair')).toEqual({ drawing: 'crosshair', hotX: 12, hotY: 12 });
    expect(touchCursorShape('grab').drawing).toBe('grab');
    expect(touchCursorShape('grabbing').drawing).toBe('grabbing');
    expect(touchCursorShape('not-allowed').drawing).toBe('not-allowed');
    expect(touchCursorShape('wait').drawing).toBe('wait');
    expect(touchCursorShape('progress').drawing).toBe('wait');
    expect(touchCursorShape('move').drawing).toBe('move');
  });

  test('the rest of the list falls back to the arrow', () => {
    for (const name of ['help', 'context-menu', 'copy', 'alias', 'zoom-in', 'zoom-out']) {
      expect(touchCursorShape(name).drawing).toBe('arrow');
    }
  });

  test('rejects unknown names', () => {
    for (const name of [
      '',
      'vertical-text',
      'POINTER',
      'url(x), pointer',
      'evil;url(x)',
      null,
      7,
    ]) {
      expect(normalizeCursorShape(name)).toBe('default');
      expect(touchCursorShape(name)).toEqual({ drawing: 'arrow', hotX: 4, hotY: 2 });
    }
  });

  test('every hot spot is inside the drawing', () => {
    for (const name of CURSOR_SHAPE_NAMES) {
      const { hotX, hotY } = touchCursorShape(name);
      expect(hotX).toBeGreaterThanOrEqual(0);
      expect(hotY).toBeGreaterThanOrEqual(0);
      expect(hotX).toBeLessThanOrEqual(TOUCH_CURSOR_VIEWBOX);
      expect(hotY).toBeLessThanOrEqual(TOUCH_CURSOR_VIEWBOX);
    }
  });
});
