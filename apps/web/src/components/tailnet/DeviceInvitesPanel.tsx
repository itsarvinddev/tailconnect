import type { DeviceInvite } from '@tailconnect/protocol';
import { Check, Copy, Trash2 } from 'lucide-react';
import { useState } from 'react';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import { ActionError } from '../ui/ActionError';
import { Button } from '../ui/Button';
import { fieldClass, SettingRow, SettingsGroup } from '../ui/SettingRow';
import { Switch } from '../ui/Switch';
import { useSettingsData } from '../ui/useSettingsData';

async function readInvites() {
  const response = await api.listDeviceInvites();
  if (response.available === false) throw new Error('invite links are not set up');
  return response.invites ?? [];
}

export function DeviceInvitesPanel() {
  const { t, locale } = useHostI18n();
  const {
    value: invites = [],
    setValue: setInvites,
    failed: unavailable,
    loading,
    refresh,
  } = useSettingsData(readInvites);
  const [multiUse, setMultiUse] = useState(false);
  const [email, setEmail] = useState('');
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [revoking, setRevoking] = useState('');
  const [copying, setCopying] = useState('');

  const create = async () => {
    if (busy) return;
    setBusy(true);
    setNotice(null);
    try {
      const invite = await api.createDeviceInvite({
        multi_use: multiUse,
        email: email.trim() || undefined,
      });
      setInvites((prev) => [invite, ...(prev ?? [])]);
      setEmail('');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('settings.changeError'));
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (id: string) => {
    setRevoking(id);
    setNotice(null);
    try {
      await api.deleteDeviceInvite(id);
      setInvites((prev) => prev?.filter((invite) => invite.id !== id));
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('settings.changeError'));
    } finally {
      setRevoking('');
    }
  };

  const copy = async (invite: DeviceInvite) => {
    setCopying(invite.id);
    setNotice(null);
    try {
      await navigator.clipboard.writeText(invite.invite_url);
      setCopiedId(invite.id);
      window.setTimeout(() => setCopiedId((c) => (c === invite.id ? null : c)), 1600);
    } catch {
      setNotice(t('settings.copyError'));
    } finally {
      setCopying('');
    }
  };

  return (
    <SettingsGroup title={t('settings.invites')}>
      <p className="leading-relaxed text-ink-2">{t('settings.inviteHint')}</p>
      {loading ? (
        <p role="status">{t('common.loading')}</p>
      ) : unavailable ? (
        <ActionError message={t('settings.invitesUnavailable')} retry={refresh} />
      ) : (
        <>
          <SettingRow title={t('settings.multi')}>
            <Switch label={t('settings.multi')} checked={multiUse} onChange={setMultiUse} />
          </SettingRow>
          <div className="flex flex-wrap items-center gap-2">
            <input
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder={t('settings.email')}
              aria-label={t('settings.email')}
              className={`${fieldClass} flex-[1_1_16rem]`}
            />
            <Button disabled={busy} onClick={create}>
              {busy ? t('common.loading') : t('settings.create')}
            </Button>
          </div>
          {invites.length === 0 && <p className="text-ink-2">{t('settings.noInvites')}</p>}
          {invites.map((invite) => (
            <SettingRow
              key={invite.id}
              title={
                <span data-selectable className="tabular-nums">
                  {invite.invite_url}
                </span>
              }
              description={
                <span className="tabular-nums">
                  {t(invite.accepted ? 'settings.accepted' : 'settings.pending')} ·{' '}
                  {new Date(invite.created_at).toLocaleString(locale)}
                </span>
              }
            >
              <div className="flex flex-wrap gap-2">
                <Button
                  disabled={!!copying}
                  onClick={() => copy(invite)}
                  aria-label={t('share.copyLink')}
                  icon={
                    copiedId === invite.id ? (
                      <Check size={16} aria-hidden />
                    ) : (
                      <Copy size={16} aria-hidden />
                    )
                  }
                >
                  {t(copiedId === invite.id ? 'common.copied' : 'common.copy')}
                </Button>
                <Button
                  disabled={!!revoking}
                  onClick={() => revoke(invite.id)}
                  variant="ghost"
                  className="text-danger-text!"
                  aria-label={t('settings.revokeInvite')}
                  icon={<Trash2 size={16} aria-hidden />}
                >
                  {revoking === invite.id ? t('common.loading') : t('settings.revokeInvite')}
                </Button>
              </div>
            </SettingRow>
          ))}
          {notice && <ActionError message={t('settings.changeError')} detail={notice} />}
        </>
      )}
    </SettingsGroup>
  );
}
