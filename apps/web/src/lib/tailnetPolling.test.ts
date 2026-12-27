import { describe, expect, test } from 'bun:test';
import type { TailnetPeer, TailnetStatusResponse } from '@tailconnect/protocol';
import { isTailnetPeersPollable, reconcilePeerList } from './tailnetPolling';

const BASE_STATUS: TailnetStatusResponse = {
  mode: 'tailnet',
  hostname: 'studio-mac',
  backend_state: 'Running',
  ready: true,
  funnel_active: false,
  capabilities: {
    magic_dns_enabled: true,
    https_enabled: true,
    funnel_capable: false,
  },
  peer_count: 1,
  online_peer_count: 1,
};

const PEER_A: TailnetPeer = {
  id: 'peer-a',
  hostname: 'workstation',
  online: true,
  active: true,
  is_tailassist: true,
};

describe('isTailnetPeersPollable', () => {
  test('returns false for null, dev-local mode, and non-running tailscale states', () => {
    expect(isTailnetPeersPollable(null)).toBe(false);
    expect(
      isTailnetPeersPollable({
        ...BASE_STATUS,
        mode: 'dev-local',
        backend_state: 'LocalDev',
        ready: true,
      }),
    ).toBe(false);
    expect(
      isTailnetPeersPollable({
        ...BASE_STATUS,
        mode: 'dev-local',
        backend_state: 'Running',
        ready: true,
      }),
    ).toBe(false);
    expect(
      isTailnetPeersPollable({
        ...BASE_STATUS,
        backend_state: 'NeedsLogin',
        ready: false,
      }),
    ).toBe(false);
    expect(
      isTailnetPeersPollable({
        ...BASE_STATUS,
        backend_state: 'Stopped',
        ready: false,
      }),
    ).toBe(false);
  });

  test('returns true when tailnet backend_state is Running (case-insensitive)', () => {
    expect(isTailnetPeersPollable(BASE_STATUS)).toBe(true);
    expect(
      isTailnetPeersPollable({
        ...BASE_STATUS,
        backend_state: 'running',
      }),
    ).toBe(true);
  });
});

describe('reconcilePeerList', () => {
  test('keeps the same empty array reference when both prev and next are empty', () => {
    const empty: TailnetPeer[] = [];
    expect(reconcilePeerList(empty, [])).toBe(empty);
  });

  test('keeps the previous reference when serialized peer contents are unchanged', () => {
    const prev: TailnetPeer[] = [{ ...PEER_A }];
    const next: TailnetPeer[] = [{ ...PEER_A }];
    expect(reconcilePeerList(prev, next)).toBe(prev);
  });

  test('returns the new peer array when peers change or transition to/from empty', () => {
    const prev: TailnetPeer[] = [{ ...PEER_A }];
    const updated: TailnetPeer[] = [{ ...PEER_A, online: false }];
    expect(reconcilePeerList(prev, updated)).toBe(updated);

    const cleared = reconcilePeerList(prev, []);
    expect(cleared).toEqual([]);
    expect(cleared).not.toBe(prev);
  });
});
