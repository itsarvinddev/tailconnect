import type { InputEvent } from '@tailconnect/protocol';
import { apiErrorText } from './errorText';
import { resolveApiPath } from './remoteTarget';

export type MacControlLimit = 'pointer' | 'unlock' | 'unavailable';

export function macControlLimit(backend?: string, ready?: boolean): MacControlLimit | undefined {
  if (backend === 'darwin-locked-pointer' || backend === 'darwin-unlock-cgevent') {
    return ready ? 'pointer' : 'unavailable';
  }
  if (backend === 'darwin-locked-full') return ready ? 'unlock' : 'unavailable';
  if (backend === 'darwin-control-unavailable') return 'unavailable';
  return undefined;
}

export function isMacControlRestricted(limit: MacControlLimit | null | undefined): boolean {
  return limit === 'pointer' || limit === 'unavailable';
}

const WITHHELD_KEYBOARD_KINDS = new Set<InputEvent['kind']>(['key_down', 'type_text']);

export function shouldSendRemoteInput(
  kind: InputEvent['kind'],
  limit: MacControlLimit | null | undefined,
): boolean {
  if (!isMacControlRestricted(limit)) return true;
  return !WITHHELD_KEYBOARD_KINDS.has(kind);
}

export type LockedControl = 'none' | 'pointer' | 'full';

export interface SecureDesktopStatus {
  platform: string;
  supported: boolean;
  installed: boolean;
  ready: boolean;
  active: boolean;
  approval_required: boolean;
  console_session?: 'desktop' | 'locked' | 'unknown';
  locked_pointer_only?: boolean;
  remote_unlock_supported?: boolean;
  remote_unlock_enabled?: boolean;
  locked_control?: LockedControl;
  hint?: string;
}

export type SecureDesktopAction = 'install' | 'remove' | 'settings' | 'unlock_on' | 'unlock_off';

export function showRemoteUnlockSwitch(status: SecureDesktopStatus | null): boolean {
  if (!status || typeof status.remote_unlock_enabled !== 'boolean') return false;
  if (!(status.remote_unlock_supported ?? status.platform === 'darwin')) return false;
  return (
    status.remote_unlock_enabled ||
    (status.supported && (status.platform !== 'windows' || status.installed))
  );
}

export function remoteUnlockSwitchActions(status: SecureDesktopStatus): SecureDesktopAction[] {
  if (!showRemoteUnlockSwitch(status)) return [];
  if (status.remote_unlock_enabled) return ['unlock_off'];
  if (
    status.platform !== 'darwin' &&
    (!status.ready || (status.console_session && status.console_session !== 'desktop'))
  )
    return [];
  return status.platform === 'darwin' && !status.installed
    ? ['install', 'unlock_on']
    : ['unlock_on'];
}

export function remoteUnlockToggleAction(enabled: boolean): 'unlock_on' | 'unlock_off' {
  return enabled ? 'unlock_off' : 'unlock_on';
}

export function activeLockedControl(status: SecureDesktopStatus): LockedControl {
  if (status.locked_control === 'full' || status.locked_control === 'pointer') {
    return status.locked_control;
  }
  if (status.locked_control === 'none') return 'none';
  return status.locked_pointer_only ? 'pointer' : 'none';
}

export interface UpdateApplyStatus {
  available: boolean;
  state: string;
  reason?: string;
  target_version?: string;
  restart_required: boolean;
  error?: string;
  error_code?: string;
  reason_code?: string;
}

async function request<T>(path: string, body?: unknown): Promise<T> {
  const response = await fetch(resolveApiPath(path), {
    method: body === undefined ? 'GET' : 'POST',
    headers: { 'Content-Type': 'application/json' },
    cache: 'no-store',
    body: body === undefined ? undefined : JSON.stringify(body),
  }).catch(() => {
    throw new Error(apiErrorText(0, 'unreachable'));
  });
  const data = (await response.json().catch(() => null)) as {
    error?: string;
    code?: string;
  } | null;
  if (!response.ok) throw new Error(apiErrorText(response.status, data?.code, data?.error));
  if (data === null) throw new Error(apiErrorText(502));
  return data as T;
}

export const hostServices = {
  secureStatus: () => request<SecureDesktopStatus>('/api/system/secure-desktop'),
  configureSecureDesktop: (action: SecureDesktopAction) =>
    request<SecureDesktopStatus>('/api/system/secure-desktop', { action }),
  updateStatus: () => request<UpdateApplyStatus>('/api/system/update/apply'),
  installUpdate: (version: string) =>
    request<UpdateApplyStatus>('/api/system/update/apply', { expected_version: version }),
};
