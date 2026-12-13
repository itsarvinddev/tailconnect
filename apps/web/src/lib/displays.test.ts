import { describe, expect, test } from 'bun:test';
import type { DisplayInfo } from '@tailassist/protocol';
import {
  computeMonitorLayout,
  formatDisplaySummary,
  localShareDisplay,
  nextDisplaySelection,
} from './displays';

describe('Mac display selection', () => {
  const panel = {
    id: 'cg-1-0',
    name: 'Built-in',
    width: 1728,
    height: 1117,
    scale: 2,
    primary: true,
  };
  const prepared = {
    id: 'cg-7-912',
    name: 'Virtual',
    width: 1280,
    height: 720,
    scale: 1,
    primary: false,
  };
  const status = {
    display_server: 'quartz',
    displays: [panel, prepared],
    active_display_id: prepared.id,
    streaming: false,
  };
  test('adopts preparation while the physical panel remains connected', () => {
    expect(nextDisplaySelection(panel.id, panel.id, status)).toBe(prepared.id);
    expect(nextDisplaySelection('display-0', undefined, status)).toBe(prepared.id);
    // The next manual selection survives ordinary polls until the user shares.
    expect(nextDisplaySelection(panel.id, prepared.id, status)).toBe(panel.id);
    expect(nextDisplaySelection(panel.id, prepared.id, { ...status, streaming: true })).toBe(
      prepared.id,
    );
  });
  test('retains the original identity across lock and display renumbering', () => {
    expect(nextDisplaySelection(prepared.id, prepared.id, { ...status, displays: [] })).toBe(
      prepared.id,
    );
    expect(
      nextDisplaySelection(panel.id, prepared.id, {
        ...status,
        recovering: true,
        displays: [panel],
      }),
    ).toBe(prepared.id);
    const member = { ...status, display_id: prepared.id };
    expect(localShareDisplay(member)).toBe(prepared.id);
    expect(
      localShareDisplay({ ...member, displays: [panel, { ...prepared, id: 'cg-7-913' }] }),
    ).toBeUndefined();
    expect(localShareDisplay({ ...member, displays: [] })).toBeUndefined();
  });
  test('preserves primary defaults outside Mac display selection', () => {
    expect(localShareDisplay(status)).toBe(panel.id);
    expect(
      localShareDisplay({ ...status, display_server: 'wayland', display_id: prepared.id }),
    ).toBe(panel.id);
    expect(localShareDisplay({ displays: [] })).toBe('display-0');
  });
});

describe('computeMonitorLayout', () => {
  test('lays out a single ultrawide monitor filling 100% of the canvas', () => {
    const displays: DisplayInfo[] = [
      {
        id: 'display-0',
        name: 'DP-1',
        x: 0,
        y: 0,
        width: 3440,
        height: 1440,
        scale: 1,
        primary: true,
      },
    ];
    const layout = computeMonitorLayout(displays);
    expect(layout.tiles).toHaveLength(1);
    expect(layout.tiles[0]?.leftPct).toBeCloseTo(0);
    expect(layout.tiles[0]?.topPct).toBeCloseTo(0);
    expect(layout.tiles[0]?.widthPct).toBeCloseTo(100);
    expect(layout.tiles[0]?.heightPct).toBeCloseTo(100);
    expect(layout.aspectRatio).toBeCloseTo(3440 / 1440, 2);
  });

  test('normalizes negative monitor coordinates (secondary monitor left of primary)', () => {
    const displays: DisplayInfo[] = [
      {
        id: 'display-0',
        name: 'Main',
        x: 0,
        y: 0,
        width: 2560,
        height: 1440,
        scale: 1,
        primary: true,
      },
      {
        id: 'display-1',
        name: 'Left',
        x: -1920,
        y: 360,
        width: 1920,
        height: 1080,
        scale: 1,
        primary: false,
      },
    ];
    const layout = computeMonitorLayout(displays);
    const left = layout.tiles[1];
    const main = layout.tiles[0];
    expect(left?.leftPct).toBeCloseTo(0);
    expect(left?.topPct).toBeCloseTo((360 / 1440) * 100, 1);
    expect(main?.leftPct).toBeCloseTo((1920 / (1920 + 2560)) * 100, 1);
    expect(main?.widthPct).toBeCloseTo((2560 / (1920 + 2560)) * 100, 1);
  });

  test('auto-tiles multiple displays side-by-side when coordinates default to origin', () => {
    const displays: DisplayInfo[] = [
      { id: 'display-0', name: 'Built-in', width: 1440, height: 900, scale: 2, primary: true },
      { id: 'display-1', name: 'External', width: 2560, height: 1440, scale: 1, primary: false },
    ];
    const layout = computeMonitorLayout(displays);
    expect(layout.tiles[0]?.leftPct).toBeCloseTo(0);
    expect(layout.tiles[1]?.leftPct).toBeCloseTo((1440 / 4000) * 100, 1);
    expect(layout.tiles[1]?.widthPct).toBeCloseTo((2560 / 4000) * 100, 1);
  });

  test('handles empty display list gracefully', () => {
    const layout = computeMonitorLayout([]);
    expect(layout.tiles).toEqual([]);
    expect(layout.aspectRatio).toBeCloseTo(16 / 9, 2);
  });
});

describe('formatDisplaySummary', () => {
  test('omits 1x scale and displays Retina/HiDPI scale', () => {
    expect(
      formatDisplaySummary({
        id: 'd0',
        name: 'DP-1',
        width: 3440,
        height: 1440,
        scale: 1,
        primary: true,
      }),
    ).toBe('3440×1440');
    expect(
      formatDisplaySummary({
        id: 'd1',
        name: 'Retina',
        width: 3024,
        height: 1964,
        scale: 2,
        primary: true,
      }),
    ).toBe('3024×1964 · 2x');
  });
});
