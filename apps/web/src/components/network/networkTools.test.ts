import { describe, expect, test } from 'bun:test';
import { DIRECT_PASSPHRASE_MIN_LENGTH, validateDirectPassphrase } from './DirectNetworkSection';
import { normalizeWakeMAC } from './NetworkToolsPanel';
import { validateTailcatAddress } from './TailcatSection';

describe('validateDirectPassphrase', () => {
  test('enforces minimum 4 characters after trimming surrounding whitespace', () => {
    expect(DIRECT_PASSPHRASE_MIN_LENGTH).toBe(4);
    expect(validateDirectPassphrase('')).toEqual({ valid: false, value: '' });
    expect(validateDirectPassphrase('   ')).toEqual({ valid: false, value: '' });
    expect(validateDirectPassphrase('abc')).toEqual({ valid: false, value: 'abc' });
    expect(validateDirectPassphrase('  ab  ')).toEqual({ valid: false, value: 'ab' });
    expect(validateDirectPassphrase('abcd')).toEqual({ valid: true, value: 'abcd' });
    expect(validateDirectPassphrase('  my lan pass  ')).toEqual({
      valid: true,
      value: 'my lan pass',
    });
  });
});

describe('validateTailcatAddress', () => {
  test('validates tc-prefixed base64url addresses after trimming whitespace', () => {
    expect(validateTailcatAddress('')).toEqual({ valid: false, value: '' });
    expect(validateTailcatAddress('tcshort')).toEqual({ valid: false, value: 'tcshort' });
    expect(validateTailcatAddress('notc_ABCDEFGHIJKLMNOPQRSTUVWXYZ')).toEqual({
      valid: false,
      value: 'notc_ABCDEFGHIJKLMNOPQRSTUVWXYZ',
    });
    expect(validateTailcatAddress('  tcAbCdEfGhIjKlMnOpQrStUvWxYz0123_-  ')).toEqual({
      valid: true,
      value: 'tcAbCdEfGhIjKlMnOpQrStUvWxYz0123_-',
    });
  });
});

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
