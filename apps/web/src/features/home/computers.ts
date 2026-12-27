import type { TailnetPeer, TailnetStatusResponse } from '@tailconnect/protocol';

export function illustrationFor(name: string): 'laptop' | 'monitor' {
  const normalized = name.trim().toLowerCase();
  if (/laptop|book|air|pad|surface/.test(normalized)) return 'laptop';
  let hash = 0;
  for (const char of normalized) hash = (Math.imul(hash, 31) + char.charCodeAt(0)) | 0;
  return hash & 1 ? 'monitor' : 'laptop';
}

function dns(name?: string) {
  return name?.toLowerCase().replace(/\.$/, '');
}

export function isSelf(peer: TailnetPeer, status: TailnetStatusResponse | null) {
  return Boolean(
    peer.is_current_machine ||
      (peer.dns_name && dns(peer.dns_name) === dns(status?.magic_dns_name)) ||
      peer.tailnet_ips?.some((ip) => status?.tailnet_ips?.includes(ip)),
  );
}

export interface WakeTarget {
  id?: string;
  dns?: string;
  name?: string;
  mac?: string;
  online: boolean;
}

export function findWakeTarget(peer: TailnetPeer, targets: WakeTarget[]) {
  if (peer.online) return;
  return targets.find((target) => {
    if (target.online) return false;
    if (target.id && peer.id) return target.id === peer.id;
    if (target.dns && peer.dns_name) return dns(target.dns) === dns(peer.dns_name);
    return (
      !!target.name &&
      [peer.hostname, peer.machine_name].some(
        (name) => name?.toLowerCase() === target.name?.toLowerCase(),
      )
    );
  });
}

export function lastSeenTime(at: number, locale: string, now = new Date()) {
  const date = new Date(at);
  const today = date.toDateString() === now.toDateString();
  return new Intl.DateTimeFormat(
    locale,
    today ? { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' } : { dateStyle: 'short' },
  ).format(date);
}

const GO_ZERO_TIME_PREFIX = '0001-';

function isGoZeroTime(timestamp: string): boolean {
  return timestamp.startsWith(GO_ZERO_TIME_PREFIX);
}

export function offlineSince(at: string | undefined, locale: string, now = new Date()) {
  if (!at || isGoZeroTime(at)) return;
  const date = new Date(at);
  if (!Number.isFinite(date.getTime()) || date > now) return;
  const days = Math.round(
    (Date.UTC(now.getFullYear(), now.getMonth(), now.getDate()) -
      Date.UTC(date.getFullYear(), date.getMonth(), date.getDate())) /
      86400000,
  );
  return new Intl.DateTimeFormat(
    locale,
    days < 7 ? { weekday: 'long' } : { dateStyle: 'short' },
  ).format(date);
}
