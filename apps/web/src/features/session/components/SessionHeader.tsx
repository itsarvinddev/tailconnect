import { Activity, CircleDot, EyeOff, Lock, LockOpen, MousePointer2, Users } from 'lucide-react';
import { TailAssistLogo } from '../../../components/BrandLogo';
import { Button } from '../../../components/ui/Button';
import type { I18n } from '../../../lib/i18n';
import { formatRecordingDuration } from '../../../lib/recorder';
import type { DrawerTab, SessionStatus } from '../sessionHelpers';

interface SessionHeaderProps {
  pinned?: boolean;
  target: string;
  statusKey: SessionStatus;
  link: string;
  rttMs: number | null;
  people: number;
  drawer: DrawerTab;
  onOpen: (drawer: 'people' | 'stats') => void;
  recordingSec: number | null;
  requirePin?: boolean;
  requestControl?: () => void;
  requested: boolean;
  onHideControls?: () => void;
  t: I18n['t'];
}

export function SessionHeader(props: SessionHeaderProps) {
  const {
    target,
    statusKey,
    link,
    rttMs,
    people,
    drawer,
    onOpen,
    recordingSec,
    requirePin,
    requestControl,
    requested,
    onHideControls,
    t,
  } = props;
  const pending = [
    'call.requested',
    'call.connecting',
    'call.reconnecting',
    'session.controlPaused',
  ].includes(statusKey);
  const status = t(statusKey);
  const latency = rttMs === null ? '' : `${rttMs} ms`;
  const statsLabel = [t('hud.title'), link, latency].filter(Boolean).join(' · ');
  const peopleLabel = `${t('call.people')} (${people})`;
  const lockLabel = t(requirePin ? 'call.requireCode' : 'call.noCode');
  const LockIcon = requirePin ? Lock : LockOpen;
  const buttonClass =
    'min-h-11 min-w-11 gap-1.5! px-2! text-[13px]! tabular-nums text-ink! aria-expanded:bg-accent-soft aria-expanded:text-accent-text!';

  return (
    <header
      data-touch-ui
      data-chrome={props.pinned ? undefined : ''}
      className="absolute top-4 left-5 z-30 flex max-w-[calc(100%-2.5rem)] items-center gap-2 max-sm:top-2 max-sm:left-3 max-sm:max-w-[calc(100%-1.5rem)]"
    >
      <div className="session-summary ta-glass inline-flex min-w-0 items-center gap-2 rounded-2xl p-1.5 pl-3 text-ink sm:gap-3 sm:pl-4">
        <TailAssistLogo size={26} className="shrink-0" />
        <div className="min-w-0 max-w-[min(35vw,320px)] leading-5 max-sm:max-w-none" role="status">
          <p className="flex items-center gap-1.5 text-[15px] font-semibold">
            <bdi data-selectable className="truncate" title={target}>
              {target}
            </bdi>
            {requirePin !== undefined && (
              <span className="shrink-0 text-ink-2" title={lockLabel}>
                <LockIcon size={14} aria-label={lockLabel} />
              </span>
            )}
          </p>
          <p className="flex items-center gap-1.5 text-[13px] font-medium text-ink-2">
            <span className={`size-2 shrink-0 rounded-full ${pending ? 'bg-warn' : 'bg-live'}`} />
            <span className="truncate" title={status}>
              {status}
            </span>
          </p>
        </div>
        {recordingSec !== null && (
          <span
            className="inline-flex shrink-0 items-center gap-1 text-[13px] font-semibold tabular-nums text-danger-text"
            title={t('call.recording')}
          >
            <CircleDot size={16} aria-label={t('call.recording')} />
            <span className="max-sm:sr-only">{formatRecordingDuration(recordingSec)}</span>
          </span>
        )}
        <div className="flex shrink-0 items-center gap-0.5">
          {onHideControls && (
            <Button
              variant="ghost"
              className={buttonClass}
              iconOnly
              title={t('call.hideControls')}
              aria-label={t('call.hideControls')}
              onClick={onHideControls}
            >
              <EyeOff size={17} aria-hidden />
            </Button>
          )}
          <span className="mr-1 h-6 w-px bg-line-strong" />
          <Button
            variant="ghost"
            aria-label={peopleLabel}
            title={peopleLabel}
            aria-expanded={drawer === 'people'}
            className={buttonClass}
            onClick={() => onOpen('people')}
          >
            <Users size={17} aria-hidden />
            {people}
            <span className="sr-only">{t('call.people')}</span>
          </Button>
          <Button
            variant="ghost"
            aria-label={statsLabel}
            title={statsLabel}
            aria-expanded={drawer === 'stats'}
            className={buttonClass}
            onClick={() => onOpen('stats')}
          >
            <Activity size={17} aria-hidden />
            {link && <span className="max-sm:sr-only">{link}</span>}
            {latency && <span className="max-[360px]:sr-only">{latency}</span>}
            <span className="sr-only">{t('hud.title')}</span>
          </Button>
        </div>
      </div>
      {requestControl && (
        <Button
          variant="primary"
          className="request-control min-h-11 max-sm:absolute max-sm:top-[60px] max-sm:left-0 max-sm:h-auto! max-sm:max-w-[54vw] max-sm:px-3 max-sm:py-1 max-sm:text-[13px]! max-sm:whitespace-normal!"
          disabled={requested}
          aria-label={requested ? t('call.requested') : t('call.request')}
          title={requested ? t('call.requested') : t('call.request')}
          onClick={requestControl}
          icon={<MousePointer2 size={16} aria-hidden />}
        >
          <span>{t(requested ? 'call.requested' : 'call.request')}</span>
        </Button>
      )}
    </header>
  );
}
