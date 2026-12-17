export type ParsedJoinTarget =
  | {
      kind: 'desktop_room';
      scheme: 'http' | 'https';
      host: string;
      roomId: string;
      token: string;
      pin?: string;
    }
  | {
      kind: 'tailcat';
      address: string;
      roomId?: string;
      token?: string;
      pin?: string;
    }
  | {
      kind: 'direct_host';
      target: string;
    };

const TAILCAT_ADDR_RE = /^tc[A-Za-z0-9_-]{20,}$/;
const TAILCAT_EMBEDDED_RE = /\b(tc[A-Za-z0-9_-]{20,})\b/;

let activeApiBasePath = '';

export function getApiBasePath(): string {
  return activeApiBasePath;
}

export function setApiBasePath(prefix: string): void {
  const clean = prefix.trim().replace(/\/+$/, '');
  activeApiBasePath = clean;
}

export function resolveApiPath(path: string): string {
  if (!activeApiBasePath) return path;
  const normalized = path.startsWith('/') ? path : `/${path}`;
  return `${activeApiBasePath}${normalized}`;
}

export function buildRemoteProxyPrefix(scheme: 'http' | 'https', host: string): string {
  return `/api/remote/${scheme}/${host.trim()}`;
}

export function parseJoinTarget(rawInput: string): ParsedJoinTarget | null {
  const raw = rawInput.trim();
  if (!raw) return null;

  if (raw.startsWith('tailconnect://') || raw.startsWith('tailassist://')) {
    try {
      const u = new URL(raw);
      const token = u.searchParams.get('token')?.trim() || undefined;
      const pin = u.searchParams.get('pin')?.trim() || undefined;
      const roomId = u.searchParams.get('room')?.trim() || undefined;
      const tcAddr = u.searchParams.get('addr')?.trim();
      if (tcAddr && TAILCAT_ADDR_RE.test(tcAddr)) {
        return { kind: 'tailcat', address: tcAddr, roomId, token, pin };
      }
      const host = u.searchParams.get('host')?.trim();
      const scheme = u.searchParams.get('scheme') === 'http' ? 'http' : 'https';
      if (host && roomId && token) {
        return { kind: 'desktop_room', scheme, host, roomId, token, pin };
      }
      if (host) {
        return { kind: 'direct_host', target: host };
      }
    } catch {
      return null;
    }
  }

  if (TAILCAT_ADDR_RE.test(raw)) {
    return { kind: 'tailcat', address: raw };
  }
  const embeddedTailcat = raw.match(TAILCAT_EMBEDDED_RE);
  if (embeddedTailcat && /\bconnect\b/i.test(raw)) {
    return { kind: 'tailcat', address: embeddedTailcat[1] };
  }

  if (/^https?:\/\//i.test(raw)) {
    try {
      const u = new URL(raw);
      const scheme = u.protocol === 'http:' ? 'http' : 'https';
      const token = u.searchParams.get('token')?.trim();
      const pin = u.searchParams.get('pin')?.trim() || undefined;
      const roomId = u.searchParams.get('room')?.trim();
      if (roomId && token && u.host) {
        return {
          kind: 'desktop_room',
          scheme,
          host: u.host,
          roomId,
          token,
          pin,
        };
      }
      if (u.host) {
        return { kind: 'direct_host', target: `${scheme}://${u.host}` };
      }
    } catch {
      return null;
    }
  }

  if (!/\s/.test(raw) && raw.length >= 2) {
    return { kind: 'direct_host', target: raw };
  }

  return null;
}

export function isSameBrowserOrigin(scheme: 'http' | 'https', host: string): boolean {
  if (typeof window === 'undefined') return false;
  const curScheme = window.location.protocol === 'http:' ? 'http' : 'https';
  return curScheme === scheme && window.location.host.toLowerCase() === host.toLowerCase();
}
