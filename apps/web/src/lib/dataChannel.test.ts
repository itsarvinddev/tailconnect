import { describe, expect, test } from 'bun:test';
import { decodeDataChannelText } from './dataChannel';

describe('decodeDataChannelText', () => {
  test('returns string payloads unchanged', () => {
    expect(decodeDataChannelText('{"kind":"cursor_shape","shape":"text"}')).toBe(
      '{"kind":"cursor_shape","shape":"text"}',
    );
  });

  test('decodes UTF-8 ArrayBuffer payloads', () => {
    const bytes = new TextEncoder().encode('{"kind":"cursor_shape","shape":"pointer"}');
    expect(decodeDataChannelText(bytes.buffer)).toBe('{"kind":"cursor_shape","shape":"pointer"}');
  });

  test('decodes sliced ArrayBufferView payloads', () => {
    const raw = new TextEncoder().encode('XX{"kind":"quality_stats"}YY');
    const slice = new Uint8Array(raw.buffer, 2, raw.byteLength - 4);
    expect(decodeDataChannelText(slice)).toBe('{"kind":"quality_stats"}');
  });

  test('returns null for unsupported payload types', () => {
    expect(decodeDataChannelText(null)).toBeNull();
    expect(decodeDataChannelText(undefined)).toBeNull();
    expect(decodeDataChannelText(42)).toBeNull();
  });
});
