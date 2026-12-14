import { Button } from '../../../components/ui/Button';
import { t } from '../../../lib/i18n';
import type { RoomClosedState } from '../sessionHelpers';
import { SessionDialog } from './SessionPanel';

export interface RoomClosedDialogProps {
  roomClosedState: RoomClosedState | null;
  onReturnNow: () => void;
}

/**
 * Animated 3-second countdown overlay displayed when the Host closes the meeting or session.
 */
export function RoomClosedDialog({ roomClosedState, onReturnNow }: RoomClosedDialogProps) {
  if (!roomClosedState) return null;

  const { reason } = roomClosedState;
  const message =
    reason === 'Host ended the meeting'
      ? t('call.hostEnded')
      : reason === 'Removed by host' || reason === 'You were removed from the meeting'
        ? t('call.removed')
        : reason;

  return (
    <SessionDialog title={t('call.ended')} onClose={onReturnNow}>
      {message && message !== t('call.ended') && (
        <p data-selectable className="text-ink-2 [overflow-wrap:anywhere]">
          {message}
        </p>
      )}
      <p className="tabular-nums text-ink-3">
        {t('call.closing', { count: roomClosedState.secondsLeft })}
      </p>
      <Button block variant="primary" onClick={onReturnNow}>
        {t('call.return')}
      </Button>
    </SessionDialog>
  );
}
