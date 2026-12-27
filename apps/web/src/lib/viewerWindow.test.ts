import { describe, expect, test } from 'bun:test';
import type { TailnetPeer } from '@tailconnect/protocol';
import {
  chooseRemoteAccessMode,
  findViewerPeer,
  isLoopbackOrigin,
  readViewerTicket,
  stripViewerParam,
  viewerDocumentTitle,
} from './viewerWindow';

const TICKET = 'ab'.repeat(32);

describe('readViewerTicket', () => {
  test('accepts only a 64-character hex ticket', () => {
    expect(readViewerTicket(`?viewer=${TICKET}`)).toBe(TICKET);
    expect(readViewerTicket(`?room=r1&viewer=${TICKET.toUpperCase()}`)).toBe(TICKET);
    expect(readViewerTicket('')).toBeNull();
    expect(readViewerTicket('?viewer=')).toBeNull();
    expect(readViewerTicket('?viewer=abc')).toBeNull();
    expect(readViewerTicket(`?viewer=${'zz'.repeat(32)}`)).toBeNull();
    expect(readViewerTicket(`?viewer=${TICKET}00`)).toBeNull();
  });
});

describe('stripViewerParam', () => {
  test('removes only the viewer parameter', () => {
    expect(stripViewerParam(`http://127.0.0.1:7443/?viewer=${TICKET}`)).toBe('/');
    expect(stripViewerParam(`http://127.0.0.1:7443/x?a=1&viewer=${TICKET}#h`)).toBe('/x?a=1#h');
    expect(stripViewerParam('http://127.0.0.1:7443/?a=1')).toBe('/?a=1');
  });
});

describe('isLoopbackOrigin', () => {
  test('recognises the local dashboard origins', () => {
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: '127.0.0.1' })).toBe(true);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: '127.10.0.1' })).toBe(true);
    expect(isLoopbackOrigin({ protocol: 'https:', hostname: 'localhost' })).toBe(true);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: 'app.localhost' })).toBe(true);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: '[::1]' })).toBe(true);
  });

  test('rejects remote and look-alike origins', () => {
    expect(isLoopbackOrigin({ protocol: 'https:', hostname: 'box.tailabc123.ts.net' })).toBe(false);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: '100.64.1.53' })).toBe(false);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: '127.0.0.1.evil.example' })).toBe(false);
    expect(isLoopbackOrigin({ protocol: 'http:', hostname: 'localhost.evil.example' })).toBe(false);
    expect(isLoopbackOrigin({ protocol: 'file:', hostname: '' })).toBe(false);
  });
});

describe('chooseRemoteAccessMode', () => {
  test('uses a new window only when the local shell opened one', () => {
    expect(chooseRemoteAccessMode(true, { opened: true })).toBe('new-window');
    expect(chooseRemoteAccessMode(true, { opened: false })).toBe('in-window');
    expect(chooseRemoteAccessMode(true, null)).toBe('in-window');
    expect(chooseRemoteAccessMode(false, { opened: true })).toBe('in-window');
  });
});

describe('findViewerPeer', () => {
  const peers: TailnetPeer[] = [
    {
      id: 'a',
      hostname: 'laptop',
      dns_name: 'laptop.tailabc123.ts.net.',
      tailnet_ips: ['100.64.1.53'],
      online: true,
      active: true,
    },
    {
      id: 'b',
      hostname: 'desk',
      dns_name: 'desk.tailabc123.ts.net',
      tailnet_ips: ['100.64.1.54'],
      online: true,
      active: true,
    },
  ];

  test('matches by DNS name or tailnet IP', () => {
    expect(findViewerPeer(peers, 'Laptop.tailabc123.ts.net')?.id).toBe('a');
    expect(findViewerPeer(peers, '100.64.1.54')?.id).toBe('b');
    expect(findViewerPeer(peers, 'desk')).toBeUndefined();
    expect(findViewerPeer(peers, '')).toBeUndefined();
  });
});

test('viewerDocumentTitle', () => {
  expect(viewerDocumentTitle('Studio Mac')).toBe('Studio Mac · TailConnect');
});
