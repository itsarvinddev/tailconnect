import type { DisplayMatchResult } from '@tailassist/protocol';
import { X } from 'lucide-react';
import { Button } from '../../../components/ui/Button';
import type { I18n, TranslationKey } from '../../../lib/i18n';

const STATUS_KEYS: Partial<Record<DisplayMatchResult['status'], TranslationKey>> = {
  applied: 'host.displayMatched',
  already_matched: 'host.displayMatched',
  restored: 'session.displayRestored',
  nothing_to_restore: 'session.displayNothingToRestore',
  changed_elsewhere: 'session.displayChangedElsewhere',
  no_exact_mode: 'host.noMatchingMode',
  unsupported: 'session.displayMatchUnsupported',
  refused: 'session.displayMatchRefused',
  invalid: 'session.displayMatchInvalid',
  busy: 'session.displayBusy',
  failed: 'session.displayMatchFailed',
};

/** User-facing text for a host reply; null means the host never answered. */
export function displayMatchMessage(result: DisplayMatchResult | null, t: I18n['t']): string {
  if (!result) return t('session.displayMatchNoReply');
  const key = STATUS_KEYS[result.status];
  return key ? t(key) : result.message || t('session.displayMatchFailed');
}

export interface DisplayMatchNoticeProps {
  message: string;
  offerVirtual: boolean;
  busy: boolean;
  t: I18n['t'];
  onCreateVirtual: () => void;
  onDismiss: () => void;
}

/** Result of "Match my screen", shown just above the floating dock. */
export function DisplayMatchNotice({
  message,
  offerVirtual,
  busy,
  t,
  onCreateVirtual,
  onDismiss,
}: DisplayMatchNoticeProps) {
  return (
    <div
      data-touch-ui="true"
      data-chrome={offerVirtual || busy ? undefined : ''}
      role="status"
      onPointerDown={(e) => e.stopPropagation()}
      className="ta-glass absolute bottom-36 left-1/2 z-30 flex w-[min(92vw,520px)] -translate-x-1/2 flex-wrap items-center gap-2 rounded-card p-3 text-sm text-ink"
    >
      <span data-selectable className="min-w-0 flex-[1_1_160px] [overflow-wrap:anywhere]">
        {message}
      </span>
      {offerVirtual && (
        <Button disabled={busy} onClick={onCreateVirtual} variant="primary">
          {t('host.createDisplayMatched')}
        </Button>
      )}
      <Button
        aria-label={t('common.close')}
        title={t('common.close')}
        onClick={onDismiss}
        iconOnly
        variant="ghost"
      >
        <X className="size-4" />
      </Button>
    </div>
  );
}
