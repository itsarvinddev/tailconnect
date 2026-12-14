import { Copy, RefreshCw, Shield } from 'lucide-react';
import { useCallback, useState } from 'react';
import { api, type UpdateDirectNetworkRequest } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { ActionError } from '../ui/ActionError';
import { Button } from '../ui/Button';
import { fieldClass, SettingRow, SettingsGroup } from '../ui/SettingRow';
import { Switch } from '../ui/Switch';
import { useSettingsData } from '../ui/useSettingsData';

export const DIRECT_PASSPHRASE_MIN_LENGTH = 4;

/**
 * Validates an optional Direct Network LAN passphrase (minimum 4 non-space
 * characters after trimming surrounding whitespace).
 */
export function validateDirectPassphrase(raw: string): {
  valid: boolean;
  value: string;
} {
  const value = raw.trim();
  return {
    valid: value.length >= DIRECT_PASSPHRASE_MIN_LENGTH,
    value,
  };
}

export interface DirectNetworkSectionProps {
  /** When true, omits the outer section heading/border for embedding inside NetworkToolsPanel. */
  embedded?: boolean;
}

export function DirectNetworkSection({ embedded = false }: DirectNetworkSectionProps) {
  const { t } = useHostI18n();
  const {
    value: direct,
    setValue: setDirect,
    failed,
    refresh,
  } = useSettingsData(api.getDirectNetworkStatus);
  const [copying, setCopying] = useState('');
  const [busy, setBusy] = useState(false);
  const [passphraseInput, setPassphraseInput] = useState('');
  const [message, setMessage] = useState('');
  const [errorMsg, setErrorMsg] = useState('');

  const applyUpdate = useCallback(
    async (req: UpdateDirectNetworkRequest, successMessage?: string) => {
      if (busy) return;
      setBusy(true);
      setMessage('');
      setErrorMsg('');
      try {
        const updated = await api.updateDirectNetwork(req);
        setDirect(updated);
        if (successMessage) setMessage(successMessage);
        return updated;
      } catch (err) {
        setErrorMsg(err instanceof Error ? err.message : t('settings.changeError'));
        return null;
      } finally {
        setBusy(false);
      }
    },
    [busy, t, setDirect],
  );

  if (!direct)
    return (
      <SettingsGroup embedded={embedded} title={t('settings.direct')}>
        {failed ? (
          <ActionError message={t('settings.loadError')} retry={refresh} />
        ) : (
          <p role="status">{t('common.loading')}</p>
        )}
      </SettingsGroup>
    );

  const hasPassphrase = Boolean(direct.has_passphrase);
  const revokeOnDisable = direct.revoke_on_disable ?? true;
  const passphraseCheck = validateDirectPassphrase(passphraseInput);

  const handleSetPassphrase = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!passphraseCheck.valid) {
      setErrorMsg(t('host.directPassphraseTooShort'));
      return;
    }
    const updated = await applyUpdate(
      { passphrase: passphraseCheck.value },
      t('host.directPassphraseSaved'),
    );
    if (updated) {
      setPassphraseInput('');
    }
  };

  async function copyLink(url: string) {
    setCopying(url);
    setErrorMsg('');
    setMessage('');
    try {
      await navigator.clipboard.writeText(url);
      setMessage(t('host.privateLinkCopied'));
    } catch {
      setErrorMsg(t('host.clipboardDenied'));
    } finally {
      setCopying('');
    }
  }

  return (
    <SettingsGroup embedded={embedded} title={t('settings.direct')}>
      <SettingRow title={t('settings.localLink')} description={t('host.directDescription')}>
        <Switch
          label={t('settings.localLink')}
          busy={busy}
          checked={direct.enabled}
          onChange={(enabled) => applyUpdate({ enabled })}
        />
      </SettingRow>
      {direct.enabled && (
        <>
          {direct.urls?.length ? (
            direct.urls.map((url) => (
              <SettingRow
                key={url}
                title={
                  <span className="tabular-nums" data-selectable>
                    {new URL(url).origin}
                  </span>
                }
              >
                <Button
                  disabled={!!copying}
                  icon={<Copy size={16} aria-hidden />}
                  onClick={() => copyLink(url)}
                >
                  {copying === url ? t('common.loading') : t('host.copyPrivateLink')}
                </Button>
              </SettingRow>
            ))
          ) : (
            <p className="text-ink-2">{t('settings.noLinks')}</p>
          )}
          {direct.certificate_sha256 && (
            <p className="text-[13px] text-ink-2">
              {t('host.certificateFingerprint')} ·{' '}
              <span data-selectable className="tabular-nums">
                {direct.certificate_sha256}
              </span>
            </p>
          )}
          <div className="flex flex-wrap gap-2">
            <Button
              disabled={busy}
              icon={<RefreshCw size={16} aria-hidden />}
              onClick={() => applyUpdate({ rotate_token: true }, t('host.linksRegenerated'))}
            >
              {t('settings.newLink')}
            </Button>
            <Button
              disabled={busy}
              icon={<Shield size={16} aria-hidden />}
              variant="ghost"
              className="text-danger-text!"
              onClick={() =>
                applyUpdate({ revoke_sessions: true }, t('host.directSessionsRevoked'))
              }
            >
              {t('host.directRevokeSessions')}
            </Button>
          </div>
        </>
      )}
      <SettingRow title={t('settings.revoke')}>
        <Switch
          label={t('settings.revoke')}
          disabled={busy}
          checked={revokeOnDisable}
          onChange={(revoke_on_disable) => applyUpdate({ revoke_on_disable })}
        />
      </SettingRow>
      <SettingRow
        stacked
        title={t('host.directPassphrase')}
        description={t(hasPassphrase ? 'host.directPassphraseActive' : 'host.directPassphraseNone')}
      >
        <form onSubmit={handleSetPassphrase} className="flex flex-wrap items-center gap-2">
          <input
            type="password"
            value={passphraseInput}
            minLength={DIRECT_PASSPHRASE_MIN_LENGTH}
            maxLength={128}
            autoComplete="new-password"
            aria-label={t('host.directPassphrase')}
            placeholder={t('host.directPassphrasePlaceholder')}
            className={`${fieldClass} flex-[1_1_16rem]`}
            onChange={(event) => {
              setPassphraseInput(event.target.value);
              setErrorMsg('');
              setMessage('');
            }}
          />
          <Button type="submit" disabled={busy || !passphraseCheck.valid}>
            {t('host.directSetPassphrase')}
          </Button>
          {hasPassphrase && (
            <Button
              variant="ghost"
              className="text-danger-text!"
              disabled={busy}
              onClick={() =>
                applyUpdate({ clear_passphrase: true }, t('host.directPassphraseRemoved'))
              }
            >
              {t('host.directRemovePassphrase')}
            </Button>
          )}
        </form>
        {passphraseInput.length > 0 && !passphraseCheck.valid && (
          <p className="mt-2 text-warn-text">{t('host.directPassphraseTooShort')}</p>
        )}
      </SettingRow>
      {errorMsg && <ActionError message={t('settings.changeError')} detail={errorMsg} />}
      {message && (
        <p role="status" className="text-live-text">
          {message}
        </p>
      )}
    </SettingsGroup>
  );
}
