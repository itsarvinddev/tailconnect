import type { TailnetPeer, TailnetStatusResponse } from '@tailassist/protocol';

/**
 * Returns true only when Tailscale is active and running so background polling
 * avoids hitting `/api/tailnet/peers` in `--dev-local` / LAN-only mode or while
 * Tailscale is stopped / awaiting login.
 */
export function isTailnetPeersPollable(status: TailnetStatusResponse | null): boolean {
  if (!status) return false;
  if (status.mode === 'dev-local') return false;
  const state = (status.backend_state ?? '').trim().toLowerCase();
  if (state) {
    return state === 'running';
  }
  return status.mode === 'tailnet' && Boolean(status.ready);
}

/**
 * Reconciles an incoming Tailscale peer list against the previous state while
 * preserving referential equality when empty or unchanged so LAN-only host
 * cards do not flicker or re-render unnecessarily.
 */
export function reconcilePeerList(prev: TailnetPeer[], next: TailnetPeer[]): TailnetPeer[] {
  if (next.length === 0) {
    return prev.length === 0 ? prev : [];
  }
  if (prev.length === next.length && JSON.stringify(prev) === JSON.stringify(next)) {
    return prev;
  }
  return next;
}
