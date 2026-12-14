import { CircleDot, Lock, LockOpen, MousePointer2 } from 'lucide-react';
import { TailAssistLogo } from '../../../components/BrandLogo';
import { Button } from '../../../components/ui/Button';
import type { I18n } from '../../../lib/i18n';
import { formatRecordingDuration } from '../../../lib/recorder';

interface SessionHeaderProps {
  name: string;
  meeting: string;
  sharing: boolean;
  viewing: boolean;
  waiting: boolean;
  connecting: boolean;
  reconnecting: boolean;
  controlling: boolean;
  link: string;
  recordingSec: number | null;
  requirePin?: boolean;
  requestControl?: () => void;
  requested: boolean;
  t: I18n['t'];
}

export function SessionHeader({
  name,
  meeting,
  sharing,
  viewing,
  waiting,
  connecting,
  reconnecting,
  controlling,
  link,
  recordingSec,
  requirePin,
  requestControl,
  requested,
  t,
}: SessionHeaderProps) {
  const status = waiting
    ? t('call.requested')
    : reconnecting
      ? t('call.reconnecting')
      : connecting
        ? t('call.connecting')
        : viewing
          ? t(controlling ? 'call.controlling' : 'call.viewing', { name })
          : sharing
            ? t('call.sharing')
            : meeting;
  const pending = waiting || connecting || reconnecting;
  return (
    <header
      data-touch-ui
      data-chrome
      className="absolute top-4 left-5 z-30 flex max-w-[calc(100%-2.5rem)] items-center gap-2 max-sm:top-3 max-sm:left-3 max-sm:max-w-[calc(100%-1.5rem)]"
    >
      <div className="ta-glass inline-flex min-h-12 min-w-0 max-w-full items-center gap-2.5 rounded-full px-5 text-base font-medium text-ink max-sm:gap-2 max-sm:px-3 max-sm:text-sm">
        <TailAssistLogo size={28} className="shrink-0" />
        <span aria-hidden className="mr-4 hidden font-display text-lg font-bold sm:inline">
          TailAssist
        </span>
        <span className={`size-2.5 shrink-0 rounded-full ${pending ? 'bg-warn' : 'bg-live'}`} />
        <span data-selectable role="status" className="truncate" title={status}>
          {status}
        </span>
        {link && (
          <span data-selectable className="shrink-0">
            <span aria-hidden className="mr-2.5">
              ·
            </span>
            {link}
          </span>
        )}
        {requirePin !== undefined &&
          (requirePin ? (
            <Lock size={16} aria-label={t('call.requireCode')} />
          ) : (
            <LockOpen size={16} aria-label={t('call.noCode')} />
          ))}
        {recordingSec !== null && (
          <span className="inline-flex shrink-0 items-center gap-1 tabular-nums text-warn-text">
            <CircleDot size={16} aria-label={t('call.recording')} />
            {formatRecordingDuration(recordingSec)}
          </span>
        )}
      </div>
      {requestControl && (
        <Button
          variant="primary"
          className="max-sm:absolute max-sm:top-14 max-sm:left-0 max-sm:max-w-[53vw] max-sm:h-auto! max-sm:min-h-11 max-sm:px-3 max-sm:whitespace-normal!"
          disabled={requested}
          title={requested ? t('call.requested') : t('call.request')}
          onClick={requestControl}
          icon={<MousePointer2 size={16} />}
        >
          {t(requested ? 'call.requested' : 'call.request')}
        </Button>
      )}
    </header>
  );
}
