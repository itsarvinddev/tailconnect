import type { TransferRecord } from '@tailconnect/protocol';
import { Download, FileUp, Image as ImageIcon, X } from 'lucide-react';
import { Button, buttonClass } from '../../../components/ui/Button';
import { api } from '../../../lib/api';
import { t } from '../../../lib/i18n';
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
    <div className="space-y-2 border-b border-line pb-4 text-sm">
      {isInlineImage &&
        (isHost ? (
          <a
            href={hostDownloadHref}
            target="_blank"
            rel="noopener noreferrer"
            className="block overflow-hidden rounded-media border border-line bg-inset"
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
              <ImageIcon className="size-4 shrink-0 text-accent-text" />
            ) : (
              <FileUp className="size-4 shrink-0 text-accent-text" />
            )}
            <p
              data-selectable
              title={tr.safe_file_name}
              className="truncate tabular-nums text-[13px] font-medium text-ink"
            >
              {tr.safe_file_name}
            </p>
          </div>
          <p data-selectable className="mt-0.5 text-[13px] text-ink-3">
            {formatSize(tr.size_bytes)}
            {tr.sender_name ? ` · ${tr.sender_name}` : ''}
            {' · '}
            <span className={tr.status === 'completed' ? 'text-live-text' : 'text-ink-2'}>
              {tr.status === 'completed'
                ? t('call.verified')
                : tr.status === 'in_progress'
                  ? `${pct}%`
                  : tr.status === 'offered'
                    ? t('call.requested')
                    : t(`call.${tr.status}`)}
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
                className={buttonClass({ size: 'sm' })}
              >
                <Download className="size-4" />
                {t('call.save')}
              </a>
            ) : (
              <Button
                aria-label={
                  isDownloading
                    ? `${t('common.cancel')} ${tr.safe_file_name}`
                    : `${t('call.save')} ${tr.safe_file_name}`
                }
                onClick={() => onDownloadRoomTransfer(tr)}
                size="sm"
              >
                {isDownloading ? <X className="size-4" /> : <Download className="size-4" />}
                {t(isDownloading ? 'common.cancel' : 'call.save')}
              </Button>
            ))}
          {canCancel && (
            <Button
              aria-label={t('common.cancel')}
              title={t('common.cancel')}
              onClick={() => onCancelTransfer(tr.id)}
              size="sm"
              iconOnly
              variant="ghost"
            >
              <X className="size-4" />
            </Button>
          )}
        </div>
      </div>

      {tr.delivery_error && (
        <p data-selectable role="status" className="text-[13px] text-warn-text">
          {tr.delivery_error}
        </p>
      )}
      {(tr.status === 'in_progress' || tr.status === 'approved') && (
        <div className="h-1 w-full overflow-hidden rounded-full bg-surface-active">
          <div className="h-full bg-accent " style={{ width: `${pct}%` }} />
        </div>
      )}

      {isHost && tr.status === 'offered' && (
        <div className="flex items-center gap-1.5 pt-0.5">
          <Button onClick={() => onHostTransferDecision(tr.id, true)} variant="primary">
            {t('call.accept')}
          </Button>
          <Button onClick={() => onHostTransferDecision(tr.id, false)} variant="quiet">
            {t('call.decline')}
          </Button>
        </div>
      )}
    </div>
  );
}
