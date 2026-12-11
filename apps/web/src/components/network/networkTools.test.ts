import { describe, expect, test } from 'bun:test';
import { normalizeWakeMAC } from './NetworkToolsPanel';

describe('normalizeWakeMAC', () => {
  test('normalizes colon, dash, and Cisco dot MAC formats to uppercase colon-separated form', () => {
    expect(normalizeWakeMAC('aa:bb:cc:dd:ee:ff')).toBe('AA:BB:CC:DD:EE:FF');
    expect(normalizeWakeMAC('AA-BB-CC-DD-EE-FF')).toBe('AA:BB:CC:DD:EE:FF');
    expect(normalizeWakeMAC('  aabb.ccdd.eeff  ')).toBe('AA:BB:CC:DD:EE:FF');
  });

  test('rejects mixed separators and hostnames so peers are not misrouted as MACs', () => {
    for (const invalid of [
      'aa:bb-cc:dd-ee:ff',
      'aa-bb:cc-dd:ee-ff',
      'aabb.ccdd:eeff',
      'workstation-1',
      'my-host.tailnet.ts.net',
      'aa:bb:cc:dd:ee',
      'gg:bb:cc:dd:ee:ff',
      '',
    ]) {
      expect(normalizeWakeMAC(invalid)).toBeNull();
    }
  });
});
