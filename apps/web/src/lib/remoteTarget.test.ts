import { afterEach, describe, expect, it } from 'bun:test';
import {
  buildRemoteProxyPrefix,
  getApiBasePath,
  parseJoinTarget,
  resolveApiPath,
  setApiBasePath,
} from './remoteTarget';

afterEach(() => {
  setApiBasePath('');
});

describe('remoteTarget cross-topology routing & invite parser', () => {
  it('resolves local and proxied API paths cleanly', () => {
    expect(getApiBasePath()).toBe('');
    expect(resolveApiPath('/api/health')).toBe('/api/health');

    const prefix = buildRemoteProxyPrefix('https', 'tailassist.tailabc123.ts.net');
    setApiBasePath(prefix);
    expect(resolveApiPath('/api/rooms/rm_1/join')).toBe(
      '/api/remote/https/tailassist.tailabc123.ts.net/api/rooms/rm_1/join',
    );
  });

  it('parses Desktop App HTTPS & Direct-IP invite links', () => {
    expect(
      parseJoinTarget('https://tailassist.tailabc123.ts.net/?room=rm_abc&token=tok_123'),
    ).toEqual({
      kind: 'desktop_room',
      scheme: 'https',
      host: 'tailassist.tailabc123.ts.net',
      roomId: 'rm_abc',
      token: 'tok_123',
      pin: undefined,
    });

    expect(parseJoinTarget('http://100.64.3.7:18788/?room=rm_mac&token=t9&pin=123456')).toEqual({
      kind: 'desktop_room',
      scheme: 'http',
      host: '100.64.3.7:18788',
      roomId: 'rm_mac',
      token: 't9',
      pin: '123456',
    });
  });

  it('parses custom tailassist:// deep links and bare Tailscale hosts', () => {
    expect(parseJoinTarget('tailassist://join?host=mac.tail.ts.net&room=rm_1&token=tok_2')).toEqual(
      {
        kind: 'desktop_room',
        scheme: 'https',
        host: 'mac.tail.ts.net',
        roomId: 'rm_1',
        token: 'tok_2',
        pin: undefined,
      },
    );

    expect(parseJoinTarget('100.64.2.76')).toEqual({
      kind: 'direct_host',
      target: '100.64.2.76',
    });
  });
});
