import { siteBeaconUrl } from './config';

export type DownloadSource = 'quick' | 'list';

export type BeaconPayload =
  | { type: 'pageview'; path: string; ref?: string }
  | { type: 'download'; asset: string; source: DownloadSource };

const pathPattern = /^\/[a-z0-9/-]{0,63}$/;
const hostPattern = /^[a-z0-9.-]{1,100}$/;
const assetPattern =
  /^(darwin|windows|linux)_(amd64|arm64|universal)(-setup\.exe|\.dmg|\.zip|\.app\.tar\.gz|\.deb|\.rpm|\.pkg\.tar\.zst|\.AppImage|\.tar\.gz)$/;

export function normalizePath(raw: string): string | null {
  let path = raw.split(/[?#]/, 1)[0]?.toLowerCase() ?? '';
  path = path.replace(/\/index\.html$/, '/').replace(/\.html$/, '');
  if (path.length > 1) path = path.replace(/\/+$/, '');
  if (path === '') path = '/';
  return pathPattern.test(path) ? path : null;
}

function bareHost(host: string) {
  return host.replace(/^www\./, '');
}

export function referrerHost(referrer: string, siteHost: string): string | undefined {
  if (!referrer) return undefined;
  let url: URL;
  try {
    url = new URL(referrer);
  } catch {
    return undefined;
  }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return undefined;
  const host = url.hostname.toLowerCase();
  if (!hostPattern.test(host)) return undefined;
  if (bareHost(host) === bareHost(siteHost.toLowerCase())) return undefined;
  return host;
}

export function pageviewPayload(
  pathname: string,
  referrer: string,
  siteHost: string,
): BeaconPayload | null {
  const path = normalizePath(pathname);
  if (!path) return null;
  const ref = referrerHost(referrer, siteHost);
  return ref ? { type: 'pageview', path, ref } : { type: 'pageview', path };
}

export function downloadPayload(suffix: string, source: DownloadSource): BeaconPayload | null {
  return assetPattern.test(suffix) ? { type: 'download', asset: suffix, source } : null;
}

export interface PrivacySignals {
  doNotTrack?: string | null;
  globalPrivacyControl?: boolean;
}

export function trackingAllowed(signals: PrivacySignals): boolean {
  return signals.doNotTrack !== '1' && signals.globalPrivacyControl !== true;
}

export function send(payload: BeaconPayload | null): void {
  if (!payload || import.meta.env?.DEV || typeof navigator === 'undefined') return;
  const signals = navigator as Navigator & PrivacySignals;
  if (!trackingAllowed(signals)) return;
  const body = JSON.stringify(payload);
  try {
    if (navigator.sendBeacon?.(siteBeaconUrl, body)) return;
    void fetch(siteBeaconUrl, {
      method: 'POST',
      body,
      mode: 'no-cors',
      credentials: 'omit',
      keepalive: true,
    }).catch(() => {});
  } catch {
    return;
  }
}

export function trackPageview(): void {
  send(pageviewPayload(location.pathname, document.referrer, location.hostname));
}

export function trackDownload(suffix: string, source: DownloadSource): void {
  send(downloadPayload(suffix, source));
}
