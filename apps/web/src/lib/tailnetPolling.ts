import type { TailnetPeer, TailnetStatusResponse } from '@tailconnect/protocol';

export function isTailnetPeersPollable(status: TailnetStatusResponse | null): boolean {
  if (!status) return false;
  if (status.mode === 'dev-local') return false;
  const state = (status.backend_state ?? '').trim().toLowerCase();
  if (state) {
    return state === 'running';
  }
  return status.mode === 'tailnet' && Boolean(status.ready);
}

export function reconcilePeerList(prev: TailnetPeer[], next: TailnetPeer[]): TailnetPeer[] {
  if (next.length === 0) {
    return prev.length === 0 ? prev : [];
  }
  if (prev.length === next.length && JSON.stringify(prev) === JSON.stringify(next)) {
    return prev;
  }
  return next;
}
