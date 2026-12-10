/**
 * Cross-topology target routing and invite parser enabling:
 *  - Desktop App <-> Desktop App via same-origin `/api/remote/{scheme}/{host}`
 *  - Desktop App <-> Browser via direct URLs or invite links
 *  - Browser <-> Browser via `/api/b2b/*` signaling links or zero-server SDP codes
 */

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
      kind: 'b2b_room';
      roomId: string;
      token: string;
      signalBaseURL?: string;
      pin?: string;
    }
  | {
      kind: 'b2b_code';
      role: 'offer' | 'answer';
      code: string;
    }
  | {
      kind: 'direct_host';
      target: string;
    };

let activeApiBasePath = '';

/**
 * Returns the active API base prefix (empty for local/current origin, or
 * `/api/remote/{scheme}/{host}` when the Desktop App is connected to a remote
 * TailAssist host inside the same window).
 */
export function getApiBasePath(): string {
  return activeApiBasePath;
}

/**
 * Sets or clears the active API base prefix used by `api.ts` and `ws.ts`.
 */
export function setApiBasePath(prefix: string): void {
  const clean = prefix.trim().replace(/\/+$/, '');
  activeApiBasePath = clean;
}

/**
 * Resolves a TailAssist `/api/...` path against the currently active target
 * host prefix.
 */
export function resolveApiPath(path: string): string {
  if (!activeApiBasePath) return path;
  const normalized = path.startsWith('/') ? path : `/${path}`;
  return `${activeApiBasePath}${normalized}`;
}

/**
 * Builds the local Desktop App's same-origin proxy prefix for a remote host.
 */
export function buildRemoteProxyPrefix(scheme: 'http' | 'https', host: string): string {
  return `/api/remote/${scheme}/${host.trim()}`;
}

/**
 * Parses any pasted TailAssist invite link, `tailassist://` URI, Browser-to-Browser
 * relay link, zero-server `TA-P2P-*` code, or bare hostname/Tailscale IP.
 */
export function parseJoinTarget(rawInput: string): ParsedJoinTarget | null {
  const raw = rawInput.trim();
  if (!raw) return null;

  // 1. Zero-server Browser-to-Browser SDP exchange codes.
  if (raw.startsWith('TA-P2P-OFFER-')) {
    return { kind: 'b2b_code', role: 'offer', code: raw };
  }
  if (raw.startsWith('TA-P2P-ANSWER-')) {
    return { kind: 'b2b_code', role: 'answer', code: raw };
  }

  // 2. Custom desktop deep link: tailassist://join?host=...&room=...&token=...
  if (raw.startsWith('tailassist://')) {
    try {
      const u = new URL(raw);
      const b2b = u.searchParams.get('b2b')?.trim();
      const token = u.searchParams.get('token')?.trim();
      const pin = u.searchParams.get('pin')?.trim() || undefined;
      if (b2b && token) {
        return {
          kind: 'b2b_room',
          roomId: b2b,
          token,
          signalBaseURL: u.searchParams.get('signal')?.trim() || undefined,
          pin,
        };
      }
      const roomId = u.searchParams.get('room')?.trim();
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

  // 3. Standard http:// or https:// URLs (Desktop/Agent invite or Browser P2P invite).
  if (/^https?:\/\//i.test(raw)) {
    try {
      const u = new URL(raw);
      const scheme = u.protocol === 'http:' ? 'http' : 'https';
      const b2b = u.searchParams.get('b2b')?.trim();
      const token = u.searchParams.get('token')?.trim();
      const pin = u.searchParams.get('pin')?.trim() || undefined;
      if (b2b && token) {
        return {
          kind: 'b2b_room',
          roomId: b2b,
          token,
          signalBaseURL: u.searchParams.get('signal')?.trim() || u.origin,
          pin,
        };
      }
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

  // 4. Relative query-only paste like ?b2b=...&token=... or ?room=...&token=...
  if (raw.startsWith('?')) {
    try {
      const params = new URLSearchParams(raw);
      const b2b = params.get('b2b')?.trim();
      const token = params.get('token')?.trim();
      if (b2b && token) {
        return {
          kind: 'b2b_room',
          roomId: b2b,
          token,
          signalBaseURL: params.get('signal')?.trim() || undefined,
          pin: params.get('pin')?.trim() || undefined,
        };
      }
    } catch {
      return null;
    }
  }

  // 5. Bare Tailscale hostname, MagicDNS FQDN, or IP[:port].
  if (!/\s/.test(raw) && raw.length >= 2) {
    return { kind: 'direct_host', target: raw };
  }

  return null;
}

/**
 * Checks whether a parsed desktop room points to the same origin the browser is
 * already loaded from (meaning no `/api/remote/...` proxy prefix is needed).
 */
export function isSameBrowserOrigin(scheme: 'http' | 'https', host: string): boolean {
  if (typeof window === 'undefined') return false;
  const curScheme = window.location.protocol === 'http:' ? 'http' : 'https';
  return curScheme === scheme && window.location.host.toLowerCase() === host.toLowerCase();
}
