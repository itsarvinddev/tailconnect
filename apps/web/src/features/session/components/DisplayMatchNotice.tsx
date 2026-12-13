import type { DisplayMatchResult } from '@tailassist/protocol';
import { X } from 'lucide-react';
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
      role="status"
      onPointerDown={(e) => e.stopPropagation()}
      className="ta-dock-shadow absolute bottom-16 left-1/2 z-20 flex max-w-[min(92vw,520px)] -translate-x-1/2 items-center gap-2 rounded-[10px] border border-line-strong bg-dock px-3 py-2 text-xs text-ink backdrop-blur-md"
    >
      <span className="min-w-0 flex-1">{message}</span>
      {offerVirtual && (
        <button
          type="button"
          disabled={busy}
          onClick={onCreateVirtual}
          className="inline-flex h-7 shrink-0 items-center rounded-md border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
        >
          {t('host.createDisplayMatched')}
        </button>
      )}
      <button
        type="button"
        aria-label={t('common.close')}
        title={t('common.close')}
        onClick={onDismiss}
        className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface-hover hover:text-ink"
      >
        <X className="h-3.5 w-3.5" />
      </button>
    </div>
  );
}
