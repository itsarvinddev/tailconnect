import { describe, expect, test } from 'bun:test';
import {
  INITIAL_NATIVE_VIDEO_STATE,
  normalizeNativeVideoState,
  resolveFastStreamHost,
} from './nativeVideo';

describe('nativeVideo plane state normalization', () => {
  test('returns inactive for missing or false payloads', () => {
    expect(normalizeNativeVideoState(null)).toEqual(INITIAL_NATIVE_VIDEO_STATE);
    expect(normalizeNativeVideoState(undefined)).toEqual(INITIAL_NATIVE_VIDEO_STATE);
    expect(normalizeNativeVideoState({ active: false, codec: 'h265' })).toEqual(
      INITIAL_NATIVE_VIDEO_STATE,
    );
  });

  test('normalizes valid active zero-copy GPU plane state', () => {
    expect(
      normalizeNativeVideoState({
        active: true,
        codec: 'h265',
        hdr: true,
        chroma444: true,
        width: 3840.4,
        height: 2160,
        decodeUs: 840,
        transport: 'tailcat-udp',
      }),
    ).toEqual({
      active: true,
      codec: 'h265',
      hdr: true,
      chroma444: true,
      width: 3840,
      height: 2160,
      decodeUs: 840,
      transport: 'tailcat-udp',
    });
  });

  test('drops unknown transport and invalid dimensions', () => {
    expect(
      normalizeNativeVideoState({
        active: true,
        width: -10,
        height: Number.NaN,
        decodeUs: -5,
        transport: 'bogus',
      }),
    ).toEqual({ active: true });
  });

  test('resolves faststream UDP host from remote and tailcat proxy prefixes', () => {
    expect(resolveFastStreamHost('/api/remote/https/my-pc.tailnet.ts.net:443')).toBe(
      'my-pc.tailnet.ts.net',
    );
    expect(resolveFastStreamHost('/api/remote/http/100.64.0.12:7443')).toBe('100.64.0.12');
    expect(resolveFastStreamHost('/api/remote/http/[fd7a:115c::1]:7443')).toBe('fd7a:115c::1');
    expect(resolveFastStreamHost('/api/tailcat/proxy', '127.0.0.1')).toBe('');
    expect(resolveFastStreamHost('', '127.0.0.1')).toBe('127.0.0.1');
  });
});
