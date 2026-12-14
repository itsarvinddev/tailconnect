import type { Participant, TransferRecord } from '@tailassist/protocol';
import { ShieldAlert, X } from 'lucide-react';
import { useState } from 'react';
import { Button } from '../../../components/ui/Button';
import { type I18n, t } from '../../../lib/i18n';
import { type ControlRequest, formatSize } from '../sessionHelpers';

// The RTC client emits these existing English messages. Keep its protocol and
// unrecognized diagnostics untouched, and avoid repeating the pill's status.
export function controlStatusMessage(message: string): string | null {
  switch (message) {
    case 'View-only mode':
    case 'Remote control is active':
    case 'Waiting for host approval...':
      return null;
    case 'Host granted remote input control':
      return t('session.controlGranted');
    case 'Host switched session to View-Only':
      return t('session.controlRevoked');
    case 'Host triggered Panic Cut — all remote input revoked':
      return t('session.panicCut');
    case 'Host revoked all remote control':
      return t('call.revoked');
    default:
      return message;
  }
}

export interface SessionBannersProps {
  isHost: boolean;
  isMeSharing: boolean;
  pendingGuests: Participant[];
  controlRequests: ControlRequest[];
  incomingFileOffers: TransferRecord[];
  busyId: string | null;
  bannerNotice: string | null;
  iceUdpHintVisible: boolean;
  connectionState: string;
  iceState: string;
  t: I18n['t'];
  onApproveGuest: (participantId: string, grantInput: boolean) => void;
  onRevokeGuest: (participantId: string) => void;
  onAllowControlRequest: (participantId: string) => void;
  onDismissControlRequest: (participantId: string) => void;
  onHostTransferDecision: (transferId: string, accept: boolean) => void;
  onDismissNotice: () => void;
}

/**
 * Floating session requests and notices for
 * guest knock approvals, remote control requests, incoming file offers, and notices/errors.
 */
export function SessionBanners({
  isHost,
  isMeSharing,
  pendingGuests,
  controlRequests,
  incomingFileOffers,
  busyId,
  bannerNotice,
  iceUdpHintVisible,
  connectionState,
  iceState,
  t,
  onApproveGuest,
  onRevokeGuest,
  onAllowControlRequest,
  onDismissControlRequest,
  onHostTransferDecision,
  onDismissNotice,
}: SessionBannersProps) {
  const request = (
    id: string,
    text: string,
    allow: string,
    decline: string,
    accept: () => void,
    reject: () => void,
    approving = false,
    rejecting = false,
  ) => (
    <div
      key={id}
      className="flex flex-wrap items-center justify-between gap-3 rounded-card bg-surface p-4 text-sm"
    >
      <p data-selectable className="min-w-0 flex-[1_1_200px] [overflow-wrap:anywhere]">
        {text}
      </p>
      <div className="flex flex-wrap gap-2">
        <Button variant="primary" disabled={approving} onClick={accept}>
          {allow}
        </Button>
        <Button disabled={rejecting} onClick={reject}>
          {decline}
        </Button>
      </div>
    </div>
  );
  return (
    <>
      {isHost &&
        pendingGuests.map((guest) =>
          request(
            guest.id,
            t('call.joinRequest', { name: guest.display_name }),
            t('call.admit'),
            t('call.decline'),
            () => onApproveGuest(guest.id, false),
            () => onRevokeGuest(guest.id),
            busyId === guest.id,
            busyId === guest.id,
          ),
        )}
      {isMeSharing &&
        controlRequests.map((req) =>
          request(
            req.participantId,
            t('call.controlRequest', { name: req.displayName }),
            t('call.allow'),
            t('clipboardOffer.dismiss'),
            () => onAllowControlRequest(req.participantId),
            () => onDismissControlRequest(req.participantId),
            busyId === req.participantId,
          ),
        )}
      {isHost &&
        incomingFileOffers.map((tr) =>
          request(
            tr.id,
            t('call.offer', {
              name: tr.sender_name || t('call.member'),
              file: tr.safe_file_name,
              size: formatSize(tr.size_bytes),
            }),
            t('call.accept'),
            t('call.decline'),
            () => onHostTransferDecision(tr.id, true),
            () => onHostTransferDecision(tr.id, false),
          ),
        )}
      {iceUdpHintVisible && (
        <div
          role="status"
          className="flex items-start gap-2 rounded-card bg-surface p-4 text-sm text-warn-text"
        >
          <ShieldAlert size={18} className="mt-1 shrink-0" />
          <details data-selectable>
            <summary className="cursor-pointer font-semibold">
              {t('diag.title')} ({connectionState} / ICE {iceState})
            </summary>
            <p className="mt-2">{t('diag.iceUdpFirewallHint')}</p>
          </details>
        </div>
      )}
      {bannerNotice && (
        <Notice key={bannerNotice} text={bannerNotice} onDismiss={onDismissNotice} t={t} />
      )}
    </>
  );
}

function Notice({ text, onDismiss, t }: { text: string; onDismiss: () => void; t: I18n['t'] }) {
  const [dismissed, setDismissed] = useState(false);
  if (dismissed) return null;
  return (
    <div
      role="status"
      className="flex items-center justify-between gap-2 rounded-card bg-surface py-2 pr-2 pl-5 text-sm text-ink"
    >
      <span data-selectable className="min-w-0 [overflow-wrap:anywhere]">
        {text}
      </span>
      <Button
        variant="ghost"
        iconOnly
        aria-label={t('common.close')}
        title={t('common.close')}
        onClick={() => {
          setDismissed(true);
          onDismiss();
        }}
      >
        <X size={18} />
      </Button>
    </div>
  );
}
