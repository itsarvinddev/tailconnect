import type { TransferRecord } from '@tailassist/protocol';
import { Download, FileUp, Image as ImageIcon, X } from 'lucide-react';
import { api } from '../../../lib/api';
import {
  canCancelTransfer,
  computeTransferProgressPct,
  formatSize,
  isInlineImageTransfer,
} from '../sessionHelpers';
import { RoomTransferImagePreview } from './RoomTransferImagePreview';

export interface TransferItemCardProps {
  transfer: TransferRecord;
  isHost: boolean;
  viewerRoomId: string;
  viewerParticipantId: string;
  viewerToken: string;
  isDownloading: boolean;
  onHostDownloadNotice: (fileName: string) => void;
  onDownloadRoomTransfer: (tr: TransferRecord) => void;
  onCancelTransfer: (transferId: string) => void;
  onHostTransferDecision: (transferId: string, accept: boolean) => void;
}

export function TransferItemCard({
  transfer: tr,
  isHost,
  viewerRoomId,
  viewerParticipantId,
  viewerToken,
  isDownloading,
  onHostDownloadNotice,
  onDownloadRoomTransfer,
  onCancelTransfer,
  onHostTransferDecision,
}: TransferItemCardProps) {
  const pct = computeTransferProgressPct(tr);
  const hostDownloadHref = isHost ? api.downloadTransferURL(tr.id) : '';
  const isInlineImage = isInlineImageTransfer(tr);
  const canCancel = canCancelTransfer(tr, isHost, viewerParticipantId);

  return (
    <div className="space-y-2 rounded-lg border border-line-strong bg-surface p-2.5 text-xs">
      {isInlineImage &&
        (isHost ? (
          <a
            href={hostDownloadHref}
            target="_blank"
            rel="noopener noreferrer"
            className="block overflow-hidden rounded-md border border-line bg-inset"
          >
            <img
              src={hostDownloadHref}
              alt={tr.safe_file_name}
              loading="lazy"
              className="max-h-44 w-full object-contain"
            />
          </a>
        ) : (
          viewerRoomId &&
          viewerParticipantId &&
          viewerToken && (
            <RoomTransferImagePreview
              roomId={viewerRoomId}
              transferId={tr.id}
              token={viewerToken}
              participantId={viewerParticipantId}
              alt={tr.safe_file_name}
            />
          )
        ))}

      <div className="flex items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            {isInlineImage ? (
              <ImageIcon className="h-3 w-3 shrink-0 text-accent-text" />
            ) : (
              <FileUp className="h-3 w-3 shrink-0 text-accent-text" />
            )}
            <p className="truncate font-mono text-[11px] font-medium text-ink">
              {tr.safe_file_name}
            </p>
          </div>
          <p className="mt-0.5 text-[10.5px] text-ink-3">
            {formatSize(tr.size_bytes)}
            {tr.sender_name ? ` · ${tr.sender_name}` : ''}
            {' · '}
            <span className={tr.status === 'completed' ? 'text-live-text' : 'text-ink-2'}>
              {tr.status === 'completed'
                ? 'Verified'
                : tr.status === 'in_progress'
                  ? `${pct}%`
                  : tr.status === 'offered'
                    ? 'Waiting approval'
                    : tr.status}
            </span>
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {tr.status === 'completed' &&
            (isHost ? (
              <a
                href={hostDownloadHref}
                download={tr.safe_file_name}
                onClick={() => onHostDownloadNotice(tr.safe_file_name)}
                className="ta-control-shadow inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-canvas px-2 text-[11px] font-medium text-ink hover:bg-surface-hover"
              >
                <Download className="h-3 w-3" />
                Save
              </a>
            ) : (
              <button
                type="button"
                aria-label={
                  isDownloading
                    ? `Cancel download of ${tr.safe_file_name}`
                    : `Save ${tr.safe_file_name}`
                }
                onClick={() => onDownloadRoomTransfer(tr)}
                className="ta-control-shadow inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-canvas px-2 text-[11px] font-medium text-ink hover:bg-surface-hover disabled:opacity-50"
              >
                {isDownloading ? <X className="h-3 w-3" /> : <Download className="h-3 w-3" />}
                {isDownloading ? 'Cancel' : 'Save'}
              </button>
            ))}
          {canCancel && (
            <button
              type="button"
              aria-label="Cancel transfer"
              onClick={() => onCancelTransfer(tr.id)}
              className="rounded p-1 text-ink-3 hover:bg-danger-soft hover:text-danger-text"
            >
              <X className="h-3 w-3" />
            </button>
          )}
        </div>
      </div>

      {tr.delivery_error && (
        <p role="status" className="text-[11px] text-warn-text">
          {tr.delivery_error}
        </p>
      )}
      {(tr.status === 'in_progress' || tr.status === 'approved') && (
        <div className="h-1 w-full overflow-hidden rounded-full bg-surface-active">
          <div className="h-full bg-accent transition-all" style={{ width: `${pct}%` }} />
        </div>
      )}

      {isHost && tr.status === 'offered' && (
        <div className="flex items-center gap-1.5 pt-0.5">
          <button
            type="button"
            onClick={() => onHostTransferDecision(tr.id, true)}
            className="ta-primary-shadow h-6 flex-1 rounded bg-accent text-[11px] font-medium text-accent-ink hover:bg-accent-hover"
          >
            Accept File
          </button>
          <button
            type="button"
            onClick={() => onHostTransferDecision(tr.id, false)}
            className="h-6 flex-1 rounded text-[11px] text-danger-text hover:bg-danger-soft"
          >
            Decline
          </button>
        </div>
      )}
    </div>
  );
}
