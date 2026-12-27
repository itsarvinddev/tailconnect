import type { DeviceInvite, TailnetStatusResponse } from '@tailconnect/protocol';
import { Download, ExternalLink, Trash2 } from 'lucide-react';
import { useEffect, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { openExternalWithFallback } from '../../components/onboarding/setupChecklist';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

export const DOWNLOAD_URL = 'https://tailconnect.com/download';

export interface InviteAccess {
  links: boolean;
  shareUrl?: string;
}

export function inviteAccess(response: { available?: boolean; share_url?: string }): InviteAccess {
  return { links: response.available !== false, shareUrl: response.share_url || undefined };
}

interface DeviceInvitesProps {
  status?: TailnetStatusResponse | null;
  onClose: () => void;
}

export function DeviceInvites({ status, onClose }: DeviceInvitesProps) {
  const { t, locale } = useHostI18n();
  const [list, setList] = useState<DeviceInvite[]>();
  const [access, setAccess] = useState<InviteAccess>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [email, setEmail] = useState('');
  const [multi, setMulti] = useState(false);
  const [loading, setLoading] = useState(true);
  const login = status?.self_login?.trim();
  useEffect(() => {
    if (!loading) return;
    let active = true;
    setError('');
    api
      .listDeviceInvites()
      .then((response) => {
        if (!active) return;
        setAccess(inviteAccess(response));
        setList(response.invites ?? []);
      })
      .catch(() => {
        if (active) setAccess(undefined);
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [loading]);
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
      setError(err instanceof Error && err.message ? err.message : t('home.tryAgain'));
    } finally {
      setBusy(false);
    }
  };
  const openSharing = async (url: string) => {
    setError('');
    try {
      await openExternalWithFallback(url, {
        hostname: window.location.hostname,
        openViaHost: api.openExternalURL,
        openWindow: (target) => window.open(target, '_blank', 'noopener,noreferrer'),
      });
    } catch {
      setError(t('home.tryAgain'));
    }
  };
  return (
    <Dialog title={t('home.inviteDevice')} onClose={onClose}>
      <section className="space-y-2">
        <h3 className="font-semibold">{t('home.addOwnTitle')}</h3>
        <p className="text-ink-2">{t('home.addOwnHint')}</p>
        {login && (
          <p data-selectable className="break-all font-medium">
            <bdi>{login}</bdi>
          </p>
        )}
        <div className="flex flex-wrap items-center gap-2">
          <CopyButton
            label={t('home.copyDownload')}
            value={DOWNLOAD_URL}
            icon={<Download size={16} />}
          />
        </div>
      </section>
      <section className="space-y-2 border-t border-line pt-4">
        <h3 className="font-semibold">{t('home.addOtherTitle')}</h3>
        <p className="text-ink-2">{t('home.addOtherHint')}</p>
        {loading ? (
          <p role="status">{t('common.loading')}</p>
        ) : !access ? (
          <div className="flex flex-wrap items-center gap-3">
            <p role="alert" className="text-warn-text">
              {t('home.tryAgain')}
            </p>
            <Button onClick={() => setLoading(true)}>{t('common.retry')}</Button>
          </div>
        ) : (
          <>
            {access.shareUrl ? (
              <Button
                icon={<ExternalLink size={16} />}
                onClick={() => void openSharing(access.shareUrl as string)}
              >
                {t('home.openSharing')}
              </Button>
            ) : (
              !access.links && <p className="text-warn-text">{t('home.invitesUnavailable')}</p>
            )}
            {access.links && (
              <>
                <h4 className="pt-2 font-medium">{t('home.inviteLinks')}</h4>
                <p className="text-ink-2">{t('home.deviceHint')}</p>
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
                {!list?.length ? (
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
            )}
          </>
        )}
      </section>
      {error && (
        <p role="alert" data-selectable className="text-danger-text">
          {error}
        </p>
      )}
    </Dialog>
  );
}
