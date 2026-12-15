import type { TailnetPeer } from '@tailassist/protocol';

/** Query parameter carrying a one-time viewer window ticket. */
export const VIEWER_PARAM = 'viewer';

const TICKET_PATTERN = /^[0-9a-f]{64}$/;

/** Returns the viewer ticket from a `location.search` string, if well formed. */
export function readViewerTicket(search: string): string | null {
  const raw = new URLSearchParams(search).get(VIEWER_PARAM)?.trim().toLowerCase() ?? '';
  return TICKET_PATTERN.test(raw) ? raw : null;
}

/** Returns `href` as a path + query + hash with the viewer parameter removed. */
export function stripViewerParam(href: string): string {
  const url = new URL(href);
  url.searchParams.delete(VIEWER_PARAM);
  return `${url.pathname}${url.search}${url.hash}`;
}

/** True when the page is served from this machine (the local dashboard). */
export function isLoopbackOrigin(loc: { protocol: string; hostname: string }): boolean {
  if (loc.protocol !== 'http:' && loc.protocol !== 'https:') return false;
  const host = loc.hostname.toLowerCase().replace(/^\[|\]$/g, '');
  if (host === 'localhost' || host.endsWith('.localhost') || host === '::1') return true;
  const octets = host.split('.');
  return (
    octets.length === 4 &&
    octets[0] === '127' &&
    octets.every((o) => /^\d{1,3}$/.test(o) && Number(o) <= 255)
  );
}

export type RemoteAccessMode = 'new-window' | 'in-window';

/**
 * Decides where a Remote Access session runs: only the local dashboard asks the
 * desktop shell for a new window, and only an `opened: true` reply keeps it there.
 */
export function chooseRemoteAccessMode(
  onLoopbackOrigin: boolean,
  reply: { opened?: boolean } | null | undefined,
): RemoteAccessMode {
  return onLoopbackOrigin && reply?.opened === true ? 'new-window' : 'in-window';
}

/** Finds the tailnet peer a viewer ticket names, by DNS name or tailnet IP. */
export function findViewerPeer(peers: TailnetPeer[], target: string): TailnetPeer | undefined {
  const want = target.trim().replace(/\.$/, '').toLowerCase();
  if (!want) return undefined;
  return peers.find(
    (p) =>
      (p.dns_name ?? '').trim().replace(/\.$/, '').toLowerCase() === want ||
      (p.tailnet_ips ?? []).some((ip) => ip.trim().toLowerCase() === want),
  );
}

export function viewerDocumentTitle(label: string): string {
  return `${label} · TailConnect`;
}
