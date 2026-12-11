import { Lock, LockOpen, RefreshCw, Shield } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api, type DirectNetworkStatus, type UpdateDirectNetworkRequest } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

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
  const [direct, setDirect] = useState<DirectNetworkStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [passphraseInput, setPassphraseInput] = useState('');
  const [message, setMessage] = useState('');
  const [errorMsg, setErrorMsg] = useState('');

  useEffect(() => {
    let active = true;
    void api
      .getDirectNetworkStatus()
      .then((status) => {
        if (active) setDirect(status);
      })
      .catch(() => {});
    return () => {
      active = false;
    };
  }, []);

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
        setErrorMsg(err instanceof Error ? err.message : String(err));
        return null;
      } finally {
        setBusy(false);
      }
    },
    [busy],
  );

  if (!direct) return null;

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

  const content = (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          {!embedded && (
            <h2 className="text-[14.5px] font-semibold text-ink">{t('host.directTitle')}</h2>
          )}
          <p className="mt-0.5 text-xs text-ink-2">{t('host.directDescription')}</p>
        </div>
        <span
          className={`inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2 py-0.5 font-mono text-[10.5px] ${
            hasPassphrase
              ? 'border-live/30 bg-live-soft text-live-text'
              : 'border-line-strong bg-surface text-ink-3'
          }`}
        >
          {hasPassphrase ? (
            <Lock className="h-3 w-3" aria-hidden="true" />
          ) : (
            <LockOpen className="h-3 w-3" aria-hidden="true" />
          )}
          {hasPassphrase ? t('host.directPassphraseActive') : t('host.directPassphraseNone')}
        </span>
      </div>

      {/* Primary Direct Network Actions: Enable/Disable, Rotate share link, Revoke all LAN sessions */}
      <div className="flex flex-wrap items-center gap-2">
        <button
          type="button"
          disabled={busy}
          className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
          onClick={() => void applyUpdate({ enabled: !direct.enabled })}
        >
          {direct.enabled ? t('host.disableDirect') : t('host.enableDirect')}
        </button>

        {direct.enabled && (
          <>
            <button
              type="button"
              disabled={busy}
              className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
              onClick={() => void applyUpdate({ rotate_token: true }, t('host.linksRegenerated'))}
            >
              <RefreshCw className="h-3 w-3 text-ink-3" aria-hidden="true" />
              {t('host.directRotateLink')}
            </button>

            <button
              type="button"
              disabled={busy}
              className="inline-flex h-8 items-center gap-1.5 rounded-md border border-danger/40 bg-danger-soft px-3 text-xs font-medium text-danger-text transition hover:bg-danger hover:text-white disabled:opacity-50"
              onClick={() =>
                void applyUpdate({ revoke_sessions: true }, t('host.directSessionsRevoked'))
              }
            >
              <Shield className="h-3 w-3" aria-hidden="true" />
              {t('host.directRevokeSessions')}
            </button>
          </>
        )}
      </div>

      {/* Revoke cached LAN sessions when Direct Network is disabled */}
      <label className="flex cursor-pointer items-center gap-2 text-xs text-ink-2">
        <input
          type="checkbox"
          checked={revokeOnDisable}
          disabled={busy}
          onChange={(e) => void applyUpdate({ revoke_on_disable: e.target.checked })}
          className="h-3.5 w-3.5 rounded border-line-strong bg-inset accent-accent"
        />
        <span>{t('host.directRevokeOnDisable')}</span>
      </label>

      {/* Optional Passphrase form */}
      <form
        onSubmit={(e) => void handleSetPassphrase(e)}
        className="flex flex-wrap items-center gap-2"
      >
        <input
          type="password"
          value={passphraseInput}
          minLength={DIRECT_PASSPHRASE_MIN_LENGTH}
          maxLength={128}
          autoComplete="new-password"
          aria-label={t('host.directPassphrase')}
          placeholder={t('host.directPassphrasePlaceholder')}
          onChange={(e) => {
            setPassphraseInput(e.target.value);
            if (errorMsg) setErrorMsg('');
          }}
          className="h-8 min-w-[200px] flex-1 rounded-md border border-line-strong bg-inset px-2.5 text-xs text-ink placeholder:text-ink-3 focus:border-accent focus:outline-none"
        />
        <button
          type="submit"
          disabled={busy || !passphraseCheck.valid}
          className="ta-control-shadow inline-flex h-8 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
        >
          {t('host.directSetPassphrase')}
        </button>
        {hasPassphrase && (
          <button
            type="button"
            disabled={busy}
            onClick={() =>
              void applyUpdate({ clear_passphrase: true }, t('host.directPassphraseRemoved'))
            }
            className="inline-flex h-8 items-center rounded-md px-2.5 text-xs font-medium text-danger-text transition hover:bg-danger-soft disabled:opacity-50"
          >
            {t('host.directRemovePassphrase')}
          </button>
        )}
      </form>
      {passphraseInput.length > 0 && !passphraseCheck.valid && (
        <p className="text-[11px] text-warn-text">{t('host.directPassphraseTooShort')}</p>
      )}

      {/* Share links + Certificate SHA-256 fingerprint */}
      {direct.enabled && (
        <div className="space-y-1.5 pt-1">
          {direct.urls.map((url) => (
            <div key={url} className="flex items-center gap-2">
              <span className="min-w-0 flex-1 truncate font-mono text-xs text-ink-2">
                {new URL(url).origin}
              </span>
              <button
                type="button"
                className="text-xs text-accent-text hover:underline"
                onClick={() => {
                  void navigator.clipboard
                    .writeText(url)
                    .then(() => setMessage(t('host.privateLinkCopied')))
                    .catch(() => setErrorMsg(t('host.clipboardDenied')));
                }}
              >
                {t('host.copyPrivateLink')}
              </button>
            </div>
          ))}
          {direct.certificate_sha256 && (
            <p className="break-all font-mono text-[10px] text-ink-3">
              {t('host.certificateFingerprint')}: {direct.certificate_sha256}
            </p>
          )}
        </div>
      )}

      {errorMsg && (
        <p role="alert" className="text-xs text-danger-text">
          {errorMsg}
        </p>
      )}
      {message && (
        <p role="status" className="text-xs text-live-text">
          {message}
        </p>
      )}
    </div>
  );

  if (embedded) return content;

  return <section className="space-y-3 border-t border-line pt-5">{content}</section>;
}
