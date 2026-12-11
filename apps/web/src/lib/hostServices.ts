import { resolveApiPath } from './remoteTarget';

export interface SecureDesktopStatus {
  platform: string;
  supported: boolean;
  installed: boolean;
  ready: boolean;
  active: boolean;
  approval_required: boolean;
  hint?: string;
}

export interface UpdateApplyStatus {
  available: boolean;
  state: string;
  reason?: string;
  target_version?: string;
  restart_required: boolean;
  error?: string;
}

async function request<T>(path: string, body?: unknown): Promise<T> {
  const response = await fetch(resolveApiPath(path), {
    method: body === undefined ? 'GET' : 'POST',
    headers: { 'Content-Type': 'application/json' },
    cache: 'no-store',
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = (await response.json().catch(() => null)) as { error?: string } | null;
  if (!response.ok) throw new Error(data?.error || `HTTP ${response.status}`);
  if (data === null) throw new Error(`Invalid JSON response (HTTP ${response.status})`);
  return data as T;
}

export const hostServices = {
  secureStatus: () => request<SecureDesktopStatus>('/api/system/secure-desktop'),
  configureSecureDesktop: (action: 'install' | 'remove' | 'settings') =>
    request<SecureDesktopStatus>('/api/system/secure-desktop', { action }),
  updateStatus: () => request<UpdateApplyStatus>('/api/system/update/apply'),
  installUpdate: (version: string) =>
    request<UpdateApplyStatus>('/api/system/update/apply', { expected_version: version }),
};
