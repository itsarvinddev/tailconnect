import { describe, expect, test } from 'bun:test';
import { fitLastSeenSize, lastSeenKey, lastSeenOverflow, parseLastSeenPref } from './lastSeen';

describe('last seen pictures', () => {
  test('one key per computer however it is named', () => {
    expect(lastSeenKey('Studio Mac')).toBe('studio-mac');
    expect(lastSeenKey('studio-mac')).toBe('studio-mac');
    expect(lastSeenKey('  Studio-Mac.example-net.ts.net. ')).toBe('studio-mac');
    expect(lastSeenKey('Büro PC #2')).toBe('büro-pc-2');
    expect(lastSeenKey('')).toBe('');
    expect(lastSeenKey(undefined)).toBe('');
    expect(lastSeenKey('...')).toBe('');
  });

  test('pictures are scaled down, never up, and keep their shape', () => {
    expect(fitLastSeenSize(2560, 1600)).toEqual({ width: 640, height: 400 });
    expect(fitLastSeenSize(320, 200)).toEqual({ width: 320, height: 200 });
    expect(fitLastSeenSize(3840, 1080)).toEqual({ width: 640, height: 180 });
    expect(fitLastSeenSize(0, 0)).toBeNull();
    expect(fitLastSeenSize(Number.NaN, 400)).toBeNull();
  });

  test('pictures are on unless the user turned them off', () => {
    expect(parseLastSeenPref(null)).toBe(true);
    expect(parseLastSeenPref('true')).toBe(true);
    expect(parseLastSeenPref('false')).toBe(false);
  });

  test('only the oldest pictures beyond the limit are dropped', () => {
    const records = [
      { key: 'a', at: 10 },
      { key: 'b', at: 30 },
      { key: 'c', at: 20 },
    ];
    expect(lastSeenOverflow(records, 2)).toEqual(['a']);
    expect(lastSeenOverflow(records, 3)).toEqual([]);
    expect(lastSeenOverflow(records, 0)).toEqual(['b', 'c', 'a']);
  });
});
