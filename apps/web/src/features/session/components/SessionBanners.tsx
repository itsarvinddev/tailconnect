import type { Participant, TransferRecord } from '@tailassist/protocol';
import { FileUp, MousePointer2, ShieldAlert, UserCheck, UserX, X } from 'lucide-react';
import type { I18n } from '../../../lib/i18n';
import { type ControlRequest, formatSize } from '../sessionHelpers';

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
 * Inline hairline notification strips below the session header:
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
  return (
    <>
      {/* Inline Knock / Approval Hairline Strips (Host only) */}
      {isHost && pendingGuests.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {pendingGuests.map((guest) => (
            <div
              key={guest.id}
              className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft/60 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <span className="h-2 w-2 animate-pulse rounded-full bg-warn" />
                <span className="font-semibold text-ink">{guest.display_name}</span>
                <span className="text-ink-2">wants to join this meeting</span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => onApproveGuest(guest.id, false)}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <UserCheck className="h-3.5 w-3.5" />
                  Admit to Meeting
                </button>
                <button
                  type="button"
                  disabled={busyId === guest.id}
                  onClick={() => onRevokeGuest(guest.id)}
                  className="inline-flex h-7 items-center gap-1 rounded-md px-2 text-danger-text transition hover:bg-danger-soft"
                >
                  <UserX className="h-3.5 w-3.5" />
                  Decline
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Inline Remote Control Request Strip (shown to whoever is currently sharing: Host A OR Member B!) */}
      {isMeSharing && controlRequests.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {controlRequests.map((req) => (
            <div
              key={req.participantId}
              className="flex flex-wrap items-center justify-between gap-3 bg-warn-soft/75 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <MousePointer2 className="h-3.5 w-3.5 text-warn-text" />
                <span className="font-semibold text-ink">{req.displayName}</span>
                <span className="text-ink-2">
                  is requesting remote mouse &amp; keyboard control of your screen
                </span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  disabled={busyId === req.participantId}
                  onClick={() => onAllowControlRequest(req.participantId)}
                  className="ta-primary-shadow inline-flex h-7 items-center gap-1 rounded-md bg-accent px-2.5 font-medium text-accent-ink transition hover:bg-accent-hover"
                >
                  <MousePointer2 className="h-3.5 w-3.5" />
                  Allow Remote Control
                </button>
                <button
                  type="button"
                  onClick={() => onDismissControlRequest(req.participantId)}
                  className="inline-flex h-7 items-center rounded-md px-2 text-ink-2 transition hover:bg-surface hover:text-ink"
                >
                  Dismiss
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Inline Incoming File Offer Strip (Host only) */}
      {isHost && incomingFileOffers.length > 0 && (
        <div className="shrink-0 divide-y divide-line border-b border-line">
          {incomingFileOffers.map((tr) => (
            <div
              key={tr.id}
              className="flex flex-wrap items-center justify-between gap-3 bg-live-soft/50 px-4 py-2 text-xs"
            >
              <div className="flex items-center gap-2">
                <FileUp className="h-3.5 w-3.5 text-live-text" />
                <span className="font-semibold text-ink">{tr.sender_name || 'Viewer'}</span>
                <span className="text-ink-2">wants to send</span>
                <span className="font-mono text-ink">{tr.safe_file_name}</span>
                <span className="text-ink-3">({formatSize(tr.size_bytes)})</span>
              </div>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => onHostTransferDecision(tr.id, true)}
                  className="ta-primary-shadow h-7 rounded-md bg-accent px-2.5 font-medium text-accent-ink hover:bg-accent-hover"
                >
                  Accept File
                </button>
                <button
                  type="button"
                  onClick={() => onHostTransferDecision(tr.id, false)}
                  className="h-7 rounded-md px-2 text-danger-text hover:bg-danger-soft"
                >
                  Decline
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {iceUdpHintVisible && (
        <div
          role="status"
          className="flex shrink-0 items-start gap-2 border-b border-warn/40 bg-warn-soft/70 px-4 py-2 text-xs text-warn-text"
        >
          <ShieldAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
          <div className="min-w-0 leading-relaxed">
            <span className="font-semibold text-ink">
              {t('diag.title')} ({connectionState} / ICE: {iceState}):
            </span>{' '}
            <span>{t('diag.iceUdpFirewallHint')}</span>
          </div>
        </div>
      )}

      {bannerNotice && (
        <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line bg-surface px-4 py-1.5 text-xs text-ink-2">
          <span>{bannerNotice}</span>
          <button type="button" onClick={onDismissNotice} className="text-ink-3 hover:text-ink">
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      )}
    </>
  );
}
