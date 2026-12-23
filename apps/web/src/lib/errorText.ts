import { getLocale, type TranslationKey, t } from './i18n';

const CODE_KEYS: Record<string, TranslationKey> = {
  unreachable: 'error.unreachable',
  invalid_pin: 'error.invalidPin',
  pin_locked: 'error.tooMany',
  invalid_token: 'error.invalidLink',
  room_inactive: 'error.sessionEnded',
  host_required: 'error.hostOnly',
  active_sessions: 'error.closeRooms',
  control_required: 'error.controlRequired',
  invalid_json: 'error.reload',
  input_access_cancelled: 'error.inputCancelled',
  input_access_unavailable: 'error.inputUnavailable',
  input_access_failed: 'error.inputFailed',
};

function statusKey(status: number): TranslationKey {
  if (status === 401 || status === 403) return 'error.notAllowed';
  if (status === 404 || status === 410) return 'error.gone';
  if (status === 429) return 'error.tooMany';
  if (status >= 500) return 'error.host';
  return 'error.failed';
}

export function apiErrorText(status: number, code?: string, hostMessage?: string): string {
  const key = code ? CODE_KEYS[code] : undefined;
  if (key) return t(key);
  if (hostMessage && getLocale() === 'en') return hostMessage;
  return t(statusKey(status));
}
