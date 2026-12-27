import type { Room } from '@tailconnect/protocol';
import { QrCode, SlidersHorizontal, Users, Video } from 'lucide-react';
import { type ReactNode, useState } from 'react';
import { CopyButton } from '../../components/home/CopyButton';
import { Dialog } from '../../components/home/Dialog';
import { Button } from '../../components/ui/Button';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';
import type { HomeViewProps } from './HomeView';
import { formatPin, inviteScope } from './Invite';

type MeetingsProps = Pick<
  HomeViewProps,
  'rooms' | 'health' | 'error' | 'tailnetStatus' | 'onRefresh' | 'onOpenSession'
> & {
  actions: ReactNode;
  mobileInvite?: ReactNode;
  inviteRoomId?: string;
  onOptions?: (anchor: HTMLElement) => void;
  onQr?: () => void;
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
  mobileInvite,
  inviteRoomId,
  onOptions,
  onQr,
  activeRoom,
}: MeetingsProps) {
  const { t, locale } = useHostI18n();
  const [ending, setEnding] = useState('');
  const [problem, setProblem] = useState('');
  const [confirm, setConfirm] = useState('');
  const selected = rooms.find((room) => !room.closed && room.id === confirm);
  const ready = !error && health?.status === 'ok';
  const end = async (id: string) => {
    setEnding(id);
    setProblem('');
    try {
      await api.closeRoom(id);
      setConfirm('');
      await onRefresh();
    } catch (err) {
      setConfirm('');
      setProblem(err instanceof Error ? err.message : t('home.tryAgain'));
    } finally {
      setEnding('');
    }
  };
  const rank = (room: Room) => (room.closed ? 2 : room.id === activeRoom?.id ? 0 : 1);
  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <h1 className="hidden font-display text-[32px] leading-tight font-bold md:block xl:text-[36px]">
          {t('home.meetings')}
        </h1>
        <div className="grid w-full grid-cols-2 gap-2 md:flex md:w-auto md:flex-wrap">
          {actions}
        </div>
      </div>
      {mobileInvite && <div className="md:hidden">{mobileInvite}</div>}
      {ready && selected && (
        <Dialog title={t('home.endConfirm')} onClose={() => setConfirm('')}>
          <p>{selected.title || t('session.remoteSession')}</p>
          <div className="flex flex-wrap justify-end gap-2">
            <Button disabled={!!ending} onClick={() => setConfirm('')}>
              {t('common.cancel')}
            </Button>
            <Button disabled={!!ending} variant="danger" onClick={() => void end(selected.id)}>
              {t(ending ? 'common.loading' : 'home.end')}
            </Button>
          </div>
        </Dialog>
      )}
      {problem && (
        <p role="alert" data-selectable className="text-danger-text">
          {problem}
        </p>
      )}
      {!health && !error ? (
        <p role="status">{t('common.loading')}</p>
      ) : (
        rooms.length === 0 &&
        ready && (
          <div className="flex flex-col items-center gap-3 rounded-2xl border border-dashed border-line-strong py-14 text-center text-ink-2">
            <Video size={32} aria-hidden strokeWidth={1.5} />
            <p>{t('home.noMeetings')}</p>
          </div>
        )
      )}
      {ready && (
        <div className="divide-y divide-line overflow-clip rounded-2xl border-line bg-surface not-empty:border">
          {[...rooms]
            .sort((a, b) => rank(a) - rank(b))
            .map((room) => (
              <article
                key={room.id}
                className="flex flex-wrap items-center justify-between gap-4 p-4 md:p-5"
              >
                <div className="min-w-0 flex-1 basis-52">
                  <div className="flex items-center justify-between gap-2">
                    <h2 className="font-display text-xl font-bold [overflow-wrap:anywhere]">
                      {room.title || t('session.remoteSession')}
                    </h2>
                    {room.id === inviteRoomId && onOptions && (
                      <Button
                        variant="ghost"
                        iconOnly
                        className="md:hidden"
                        aria-label={t('home.options')}
                        aria-haspopup="dialog"
                        onClick={(event) => onOptions(event.currentTarget)}
                      >
                        <SlidersHorizontal size={18} />
                      </Button>
                    )}
                  </div>
                  <p className="mt-1 flex flex-wrap items-center gap-2 text-sm text-ink-2 tabular-nums">
                    <span
                      className={`size-2 rounded-full ${room.closed ? 'bg-ink-3' : 'bg-live'}`}
                    />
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
                  </p>
                  {!room.closed && (
                    <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-ink-2">
                      {!room.direct_remote && (
                        <span>
                          {t(inviteScope(room, tailnetStatus))} ·{' '}
                          {room.require_pin === false ? (
                            t('home.noPin')
                          ) : room.pin ? (
                            <span data-selectable className="font-semibold tabular-nums">
                              {t('share.pin')} {formatPin(room.pin)}
                            </span>
                          ) : (
                            t('home.pinOn')
                          )}
                        </span>
                      )}
                      {room.approved_count != null && (
                        <span className="inline-flex items-center gap-1.5">
                          <Users size={16} aria-hidden />
                          {t('call.approved')} {room.approved_count}
                        </span>
                      )}
                      {room.pending_count > 0 && (
                        <b className="text-warn-text">
                          {t('home.pending')} {room.pending_count}
                        </b>
                      )}
                      {room.participants
                        ?.filter(
                          (person) =>
                            person.role !== 'host' &&
                            person.approval_state === 'approved' &&
                            person.input_granted,
                        )
                        .map((person) => (
                          <span
                            key={person.id}
                            className="text-accent-text [overflow-wrap:anywhere]"
                          >
                            {t('session.controlOn')} · <bdi>{person.display_name}</bdi>
                          </span>
                        ))}
                    </div>
                  )}
                </div>
                {!room.closed && (
                  <div className="flex flex-wrap items-center gap-2 [&>button]:rounded-xl!">
                    <Button variant="primary" onClick={() => onOpenSession(room.id, false)}>
                      {t('home.open')}
                    </Button>
                    {!room.direct_remote && room.share_path && (
                      <CopyButton
                        value={api.shareURL(room, tailnetStatus)}
                        label={t('home.copyLink')}
                      />
                    )}
                    {room.id === inviteRoomId && room.share_path && onQr && (
                      <Button
                        iconOnly
                        aria-label={t('home.qr')}
                        aria-haspopup="dialog"
                        onClick={onQr}
                        className="md:hidden"
                      >
                        <QrCode size={18} />
                      </Button>
                    )}
                    <Button
                      variant="ghost"
                      className="text-danger-text!"
                      disabled={!!ending}
                      aria-haspopup="dialog"
                      onClick={() => setConfirm(room.id)}
                    >
                      {t(ending === room.id ? 'common.loading' : 'home.end')}
                    </Button>
                  </div>
                )}
              </article>
            ))}
        </div>
      )}
    </div>
  );
}
