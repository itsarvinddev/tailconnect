import { describe, expect, test } from 'bun:test';
import {
  createDragTracker,
  decideWindowDrop,
  PROBE_FRESH_MS,
  recordProbe,
  takeMoveSlot,
  takeProbeSlot,
} from './windowDrop';

describe('takeMoveSlot', () => {
  test('sends at most one pointer move per 16 ms', () => {
    const t = createDragTracker();
    expect(takeMoveSlot(t, 1000)).toBe(true);
    expect(takeMoveSlot(t, 1010)).toBe(false);
    expect(takeMoveSlot(t, 1015.9)).toBe(false);
    expect(takeMoveSlot(t, 1016)).toBe(true);
  });
});

describe('takeProbeSlot', () => {
  test('probes immediately, then after 130 ms', () => {
    const t = createDragTracker();
    expect(takeProbeSlot(t, 0, 10, 10)).toBe(true);
    recordProbe(t, { kind: 'none', label: '' }, 20);
    expect(takeProbeSlot(t, 129, 10, 10)).toBe(false);
    expect(takeProbeSlot(t, 130, 10, 10)).toBe(true);
  });

  test('probes earlier after 12 px of travel, but not within 100 ms', () => {
    const t = createDragTracker();
    takeProbeSlot(t, 0, 0, 0);
    recordProbe(t, { kind: 'app', label: 'Notes' }, 30);
    expect(takeProbeSlot(t, 50, 20, 0)).toBe(false);
    expect(takeProbeSlot(t, 100, 11, 0)).toBe(false);
    expect(takeProbeSlot(t, 100, 12, 0)).toBe(true);
  });

  test('never overlaps an in-flight probe', () => {
    const t = createDragTracker();
    expect(takeProbeSlot(t, 0, 0, 0)).toBe(true);
    expect(takeProbeSlot(t, 500, 100, 100)).toBe(false);
    recordProbe(t, null, 510);
    expect(takeProbeSlot(t, 510, 100, 100)).toBe(true);
  });
});

describe('decideWindowDrop', () => {
  test('maps a fresh result onto a drop', () => {
    const t = createDragTracker();
    recordProbe(t, { kind: 'app', label: 'Mail' }, 1000);
    expect(decideWindowDrop(t, 1000 + PROBE_FRESH_MS, true)).toBe('window');
    recordProbe(t, { kind: 'desktop', label: '' }, 1000);
    expect(decideWindowDrop(t, 1100, true)).toBe('desktop');
    recordProbe(t, { kind: 'none', label: '' }, 1000);
    expect(decideWindowDrop(t, 1100, true)).toBe('default');
  });

  test('re-probes a stale or missing result once', () => {
    const t = createDragTracker();
    expect(decideWindowDrop(t, 0, true)).toBe('reprobe');
    expect(decideWindowDrop(t, 0, false)).toBe('default');
    recordProbe(t, { kind: 'app', label: 'Mail' }, 1000);
    expect(decideWindowDrop(t, 1000 + PROBE_FRESH_MS + 1, true)).toBe('reprobe');
    expect(decideWindowDrop(t, 1000 + PROBE_FRESH_MS + 1, false)).toBe('default');
  });

  test('a failed probe falls back to the default drop', () => {
    const t = createDragTracker();
    recordProbe(t, null, 1000);
    expect(decideWindowDrop(t, 1000, true)).toBe('reprobe');
    expect(decideWindowDrop(t, 1000, false)).toBe('default');
  });
});
