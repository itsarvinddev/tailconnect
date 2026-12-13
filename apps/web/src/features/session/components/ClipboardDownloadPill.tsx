import { Download, X } from 'lucide-react';
import { Button } from '../../../components/ui/Button';
import type { I18n } from '../../../lib/i18n';
import { type ClipboardOffer, clipboardOfferTotalBytes } from '../clipboardOffer';
import { formatSize } from '../sessionHelpers';

export interface ClipboardDownloadPillProps {
  offer: ClipboardOffer | null;
  t: I18n['t'];
  onDownload: (offer: ClipboardOffer) => void;
  onDismiss: () => void;
}

/** Offers a file just copied on the host for download in this browser. */
export function ClipboardDownloadPill({
  offer,
  t,
  onDownload,
  onDismiss,
}: ClipboardDownloadPillProps) {
  const host = offer?.hostName || t('clipboardOffer.unknownHost');
  const size = offer ? formatSize(clipboardOfferTotalBytes(offer)) : '';
  const label = !offer
    ? ''
    : offer.transfers.length === 1
      ? t('clipboardOffer.single', { host, name: offer.transfers[0].safe_file_name, size })
      : t('clipboardOffer.multiple', { host, count: offer.transfers.length, size });

  return (
    <div
      aria-live="polite"
      data-touch-ui="true"
      onPointerDown={(e) => e.stopPropagation()}
      onPointerMove={(e) => e.stopPropagation()}
      onPointerUp={(e) => e.stopPropagation()}
      className="empty:hidden"
    >
      {offer && (
        <div className="flex flex-wrap items-center gap-2 rounded-card bg-surface p-3 text-sm text-ink">
          <span
            data-selectable
            className="min-w-0 flex-[1_1_180px] [overflow-wrap:anywhere]"
            title={label}
          >
            {label}
          </span>
          <Button onClick={() => onDownload(offer)} variant="primary">
            <Download className="size-4" aria-hidden="true" />
            {t('clipboardOffer.download')}
          </Button>
          <Button
            onClick={onDismiss}
            aria-label={t('clipboardOffer.dismiss')}
            title={t('clipboardOffer.dismiss')}
            variant="ghost"
            iconOnly
          >
            <X className="size-4" aria-hidden="true" />
          </Button>
        </div>
      )}
    </div>
  );
}
