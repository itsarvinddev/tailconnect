import { expect, test } from 'bun:test';
import type { TailnetPeer, TailnetStatusResponse } from '@tailconnect/protocol';
import { findWakeTarget, illustrationFor, isSelf, lastSeenTime, offlineSince } from './computers';

test('laptop hints win over the stable name hash', () => {
  for (const name of ['Travel Laptop', 'macBOOK', 'Air', 'Thinkpad', 'SURFACE']) {
    expect(illustrationFor(name)).toBe('laptop');
  }
  expect(illustrationFor('Den Linux')).toBe('monitor');
  expect(illustrationFor(' DEN LINUX ')).toBe('monitor');
  expect(illustrationFor('Workshop PC')).toBe('laptop');
});

const peer: TailnetPeer = {
  id: 'den',
  hostname: 'Den Linux',
  dns_name: 'den.test.',
  online: false,
  active: false,
};
test('wake requires a matching offline target and respects distinct node IDs', () => {
  const target = { id: 'den', online: false };
  expect(findWakeTarget(peer, [target])).toBe(target);
  expect(findWakeTarget(peer, [{ dns: 'DEN.test', online: false }])).toBeDefined();
  expect(
    findWakeTarget(peer, [{ id: 'other', name: peer.hostname, online: false }]),
  ).toBeUndefined();
  expect(findWakeTarget({ ...peer, online: true }, [target])).toBeUndefined();
  expect(findWakeTarget(peer, [{ ...target, online: true }])).toBeUndefined();
  expect(findWakeTarget(peer, [])).toBeUndefined();
});

test('self detection uses the flag, canonical DNS and all local addresses', () => {
  const status = {
    magic_dns_name: 'DEN.test',
    tailnet_ips: ['100.64.0.1', 'fd00::1'],
  } as TailnetStatusResponse;
  expect(isSelf(peer, status)).toBe(true);
  expect(isSelf({ ...peer, dns_name: undefined, tailnet_ips: ['fd00::1'] }, status)).toBe(true);
  expect(isSelf({ ...peer, is_current_machine: true }, null)).toBe(true);
  expect(isSelf(peer, null)).toBe(false);
});

test('picture times use local calendar days and unknown offline times stay hidden', () => {
  const now = new Date(2026, 11, 14, 9, 15);
  const yesterday = new Date(2026, 11, 13, 23, 59);
  expect(lastSeenTime(now.getTime(), 'en', now)).toBe('09:15');
  expect(lastSeenTime(yesterday.getTime(), 'de', now)).toBe(
    yesterday.toLocaleDateString('de', { dateStyle: 'short' }),
  );
  expect(offlineSince(yesterday.toISOString(), 'en', now)).toBe('Sunday');
  for (const at of [undefined, '0001-01-01T00:00:00Z', 'invalid'])
    expect(offlineSince(at, 'en', now)).toBeUndefined();
});
