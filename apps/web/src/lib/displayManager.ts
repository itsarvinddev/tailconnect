import { resolveApiPath } from './remoteTarget';

export interface DisplayMode {
  width: number;
  height: number;
  scale: number;
  refresh_hz: number;
}
export interface ManagedDisplay {
  id: string;
  name: string;
  virtual: boolean;
  current: DisplayMode;
  modes: DisplayMode[];
}
export interface DisplayManagerStatus {
  can_install_driver?: boolean;
  driver_installed?: boolean;
  backend: string;
  can_create: boolean;
  can_set_mode: boolean;
  hint?: string;
  displays: ManagedDisplay[];
}

async function displayRequest<T>(
  path: string,
  method = 'GET',
  mode?: DisplayMode | { approve: boolean },
): Promise<T> {
  const res = await fetch(resolveApiPath(path), {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: mode ? JSON.stringify(mode) : undefined,
  });
  if (!res.ok) {
    const error = await res.json().catch(() => null);
    throw new Error(error?.error ?? `Display request failed (${res.status})`);
  }
  return res.json();
}
export const displayManager = {
  installDriver: () =>
    displayRequest<DisplayManagerStatus>('/api/displays/driver/install', 'POST', { approve: true }),
  status: () => displayRequest<DisplayManagerStatus>('/api/displays/manage'),
  create: (mode: DisplayMode) =>
    displayRequest<ManagedDisplay>('/api/displays/virtual', 'POST', mode),
  remove: (id: string) =>
    displayRequest(`/api/displays/virtual/${encodeURIComponent(id)}`, 'DELETE'),
  setMode: (id: string, mode: DisplayMode) =>
    displayRequest(`/api/displays/${encodeURIComponent(id)}/mode`, 'POST', mode),
};

/** Choose an exact logical/pixel match; never resize a display to an unrelated mode. */
export function matchingDisplayMode(
  modes: DisplayMode[],
  width: number,
  height: number,
  scale: number,
): DisplayMode | undefined {
  if (!Number.isFinite(width) || !Number.isFinite(height)) return undefined;
  const wantedScale = scale >= 1.5 ? 2 : 1;
  return modes
    .filter((m) => m.width === width && m.height === height && m.scale === wantedScale)
    .sort((a, b) => b.refresh_hz - a.refresh_hz)[0];
}
export function viewerDisplayMode(width: number, height: number, scale: number): DisplayMode {
  return {
    width: Number.isFinite(width) ? Math.round(width) : 0,
    height: Number.isFinite(height) ? Math.round(height) : 0,
    scale: scale >= 1.5 ? 2 : 1,
    refresh_hz: 60,
  };
}
export function formatManagedMode(m: DisplayMode): string {
  return `${m.width} × ${m.height} · ${m.scale}× · ${Math.round(m.refresh_hz)} Hz`;
}

export function displayModeKey(m: DisplayMode): string {
  return [m.width, m.height, m.scale, m.refresh_hz].join(':');
}
