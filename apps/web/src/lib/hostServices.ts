import type { InputEvent } from '@tailassist/protocol';
import { resolveApiPath } from './remoteTarget';

/**
 * What a locked Mac lets a remote controller do:
 * - 'pointer': pointer moves only (darwin-locked-pointer).
 * - 'unlock': Remote unlock is on; keyboard, clicks and scrolling reach the lock
 *   screen so the owner can type the Mac password (darwin-locked-full).
 * - 'unavailable': no remote input at all.
 */
export type MacControlLimit = 'pointer' | 'unlock' | 'unavailable';

// An unavailable console or missing display isn't an Accessibility failure.
export function macControlLimit(backend?: string, ready?: boolean): MacControlLimit | undefined {
  if (backend === 'darwin-locked-pointer' || backend === 'darwin-unlock-cgevent') {
    return ready ? 'pointer' : 'unavailable';
  }
  if (backend === 'darwin-locked-full') return ready ? 'unlock' : 'unavailable';
  if (backend === 'darwin-control-unavailable') return 'unavailable';
  return undefined;
}

/** Remote unlock still gives full control, so it is not a setup problem. */
export function isMacControlRestricted(limit: MacControlLimit | null | undefined): boolean {
  return limit === 'pointer' || limit === 'unavailable';
}

// A key release is never withheld: the limit can change between a key going
// down and coming up, and a swallowed release would leave the key held on the
// host. The host decides what a release may do.
const WITHHELD_KEYBOARD_KINDS = new Set<InputEvent['kind']>(['key_down', 'type_text']);

/**
 * Whether the viewer sends this input event to a host in the given lock state.
 * Key presses and text are withheld while the locked Mac accepts only pointer
 * moves (or nothing): the host would drop them anyway, and on a lock screen they
 * may be a password. With Remote unlock ('unlock') and on an unlocked desktop
 * everything is sent.
 */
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
  /** Distinguishes the host switch from earlier engines with service setup only. */
  remote_unlock_supported?: boolean;
  /** Host switch for Remote unlock; absent on engines that predate it. */
  remote_unlock_enabled?: boolean;
  /** Mode of the active locked-screen lease. */
  locked_control?: LockedControl;
  hint?: string;
}

export type SecureDesktopAction = 'install' | 'remove' | 'settings' | 'unlock_on' | 'unlock_off';

/** Older Macs offered the switch before the explicit capability was added. */
export function showRemoteUnlockSwitch(status: SecureDesktopStatus | null): boolean {
  if (!status || typeof status.remote_unlock_enabled !== 'boolean') return false;
  if (!(status.remote_unlock_supported ?? status.platform === 'darwin')) return false;
  // Let the owner turn off an existing setting even after a service disappears.
  return (
    status.remote_unlock_enabled ||
    (status.supported && (status.platform !== 'windows' || status.installed))
  );
}

/** Windows setup needs separate consent. Linux has no service to install. */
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

/** The action that flips the Remote unlock switch from its current state. */
export function remoteUnlockToggleAction(enabled: boolean): 'unlock_on' | 'unlock_off' {
  return enabled ? 'unlock_off' : 'unlock_on';
}

/** The locked-screen lease the host reports, falling back to the older pointer flag. */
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
  configureSecureDesktop: (action: SecureDesktopAction) =>
    request<SecureDesktopStatus>('/api/system/secure-desktop', { action }),
  updateStatus: () => request<UpdateApplyStatus>('/api/system/update/apply'),
  installUpdate: (version: string) =>
    request<UpdateApplyStatus>('/api/system/update/apply', { expected_version: version }),
};
