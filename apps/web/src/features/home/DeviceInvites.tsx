import type { DeviceInvite } from '@tailassist/protocol';
import { Trash2 } from 'lucide-react';
import { useEffect, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

export function DeviceInvites({ onClose }: { onClose: () => void }) {
  const { t, locale } = useHostI18n();
  const [list, setList] = useState<DeviceInvite[]>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [email, setEmail] = useState('');
  const [multi, setMulti] = useState(false);
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    if (!loading) return;
    let active = true;
    setError('');
    api
      .listDeviceInvites()
      .then((response) => {
        if (active) setList(response.invites ?? []);
      })
      .catch((err) => {
        if (active) setError(err instanceof Error ? err.message : t('home.tryAgain'));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [loading, t]);
  const update = async (id?: string) => {
    setBusy(true);
    setError('');
    try {
      if (id) {
        await api.deleteDeviceInvite(id);
        setList((items) => items?.filter((invite) => invite.id !== id));
      } else {
        const invite = await api.createDeviceInvite({
          email: email.trim() || undefined,
          multi_use: multi,
        });
        setEmail('');
        setList((items) => [invite, ...(items ?? [])]);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog title={t('home.inviteDevice')} onClose={onClose}>
      <p className="text-ink-2">{t('home.deviceHint')}</p>
      {loading ? (
        <p role="status">{t('common.loading')}</p>
      ) : list ? (
        <>
          <form
            className="space-y-3"
            onSubmit={(event) => {
              event.preventDefault();
              void update();
            }}
          >
            <label className="block font-medium">
              {t('home.email')}
              <input
                type="email"
                data-selectable
                value={email}
                onChange={(event) => setEmail(event.target.value)}
                className="mt-2 h-12 w-full rounded-xl bg-inset px-3 text-base"
              />
            </label>
            <label className="flex min-h-11 items-center gap-3">
              <input
                type="checkbox"
                checked={multi}
                onChange={(event) => setMulti(event.target.checked)}
                className="size-5 accent-accent"
              />
              {t('home.multi')}
            </label>
            <Button type="submit" variant="primary" disabled={busy}>
              {t(busy ? 'common.loading' : 'home.create')}
            </Button>
          </form>
          {list.length === 0 ? (
            <p className="text-ink-2">{t('home.noInvites')}</p>
          ) : (
            list.map((invite) => (
              <div key={invite.id} className="flex flex-wrap items-center gap-2">
                <div className="min-w-0 flex-1">
                  <p data-selectable className="truncate" title={invite.invite_url}>
                    {invite.invite_url}
                  </p>
                  <p className="text-[13px] text-ink-2 tabular-nums">
                    {t(invite.accepted ? 'home.accepted' : 'home.pending')} ·{' '}
                    {new Date(invite.created_at).toLocaleDateString(locale)}
                  </p>
                </div>
                <CopyButton value={invite.invite_url} />
                <Button
                  disabled={busy}
                  variant="ghost"
                  iconOnly
                  aria-label={t('home.revoke')}
                  onClick={() => void update(invite.id)}
                >
                  <Trash2 size={16} />
                </Button>
              </div>
            ))
          )}
        </>
      ) : (
        <div className="space-y-3">
          <p className="text-warn-text" data-selectable>
            {t('home.invitesUnavailable')}
          </p>
          <Button onClick={() => setLoading(true)}>{t('common.retry')}</Button>
        </div>
      )}
      {error && (
        <p role="alert" data-selectable className="text-danger-text">
          {error}
        </p>
      )}
    </Dialog>
  );
}
