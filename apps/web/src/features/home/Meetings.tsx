import type { Room } from '@tailassist/protocol';
import { type ReactNode, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import type { HomeViewProps } from './HomeView';
import { formatPin } from './Invite';

type MeetingsProps = Pick<
  HomeViewProps,
  'rooms' | 'health' | 'error' | 'tailnetStatus' | 'onRefresh' | 'onOpenSession'
> & {
  actions: ReactNode;
  activeRoom?: Room;
};
export function Meetings({
  rooms,
  health,
  error,
  tailnetStatus,
  onOpenSession,
  onRefresh,
  actions,
  activeRoom,
}: MeetingsProps) {
  const { t, locale } = useHostI18n();
  const [ending, setEnding] = useState('');
  const [problem, setProblem] = useState('');
  const end = async (id: string) => {
    setEnding(id);
    setProblem('');
    try {
      await api.closeRoom(id);
      await onRefresh();
    } catch (err) {
      setProblem(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setEnding('');
    }
  };
  const rank = (room: Room) => (room.closed ? 2 : room.id === activeRoom?.id ? 0 : 1);
  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <h1 className="hidden font-display text-[40px] leading-[48px] font-bold md:block">
          {t('home.meetings')}
        </h1>
        <div className="flex flex-wrap gap-2">{actions}</div>
      </div>
      {problem && (
        <p role="alert" data-selectable className="text-danger-text">
          {problem}
        </p>
      )}
      {!health && !error ? (
        <p role="status">{t('common.loading')}</p>
      ) : (
        rooms.length === 0 && !error && <p className="text-ink-2">{t('home.noMeetings')}</p>
      )}
      {[...rooms]
        .sort((a, b) => rank(a) - rank(b))
        .map((room) => (
          <article
            key={room.id}
            className="flex flex-wrap items-center justify-between gap-4 rounded-card bg-surface p-5 shadow-card"
          >
            <div className="min-w-0 flex-1 basis-52">
              <h2 className="truncate font-display text-xl font-bold" title={room.title}>
                {room.title || t('session.remoteSession')}
              </h2>
              <p className="mt-1 flex flex-wrap items-center gap-2 text-sm text-ink-2 tabular-nums">
                <span className={`size-2 rounded-full ${room.closed ? 'bg-ink-3' : 'bg-live'}`} />
                {t(room.closed ? 'home.ended' : 'home.active')}
                {room.created_at && (
                  <>
                    {' '}
                    ·{' '}
                    {new Date(room.created_at).toLocaleString(locale, {
                      dateStyle: 'short',
                      timeStyle: 'short',
                    })}
                  </>
                )}
                {!room.closed && room.require_pin !== false && room.pin && !room.direct_remote && (
                  <span data-selectable>
                    · {t('share.pin')} {formatPin(room.pin)}
                  </span>
                )}
              </p>
            </div>
            {!room.closed && (
              <div className="flex flex-wrap items-center gap-2">
                <Button variant="primary" onClick={() => onOpenSession(room.id, false)}>
                  {t('home.open')}
                </Button>
                {!room.direct_remote && room.share_path && (
                  <CopyButton
                    value={api.shareURL(room, tailnetStatus)}
                    label={t('home.copyLink')}
                  />
                )}
                <Button
                  variant="ghost"
                  className="text-danger-text!"
                  disabled={!!ending}
                  onClick={() => void end(room.id)}
                >
                  {t(ending === room.id ? 'common.loading' : 'home.end')}
                </Button>
              </div>
            )}
          </article>
        ))}
    </div>
  );
}
