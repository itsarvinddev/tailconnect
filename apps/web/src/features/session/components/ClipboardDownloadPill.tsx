import { Download, X } from 'lucide-react';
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
      className="pointer-events-none absolute inset-x-0 bottom-20 z-30 flex justify-center px-3"
    >
      {offer && (
        <div className="pointer-events-auto flex max-w-md items-center gap-2 rounded-full border border-line-strong bg-dock py-1 pr-1 pl-3 text-xs text-ink shadow-md backdrop-blur-md">
          <span className="min-w-0 truncate" title={label}>
            {label}
          </span>
          <button
            type="button"
            onClick={() => onDownload(offer)}
            className="flex shrink-0 items-center gap-1 rounded-full bg-accent px-2.5 py-1 font-medium text-accent-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />
            {t('clipboardOffer.download')}
          </button>
          <button
            type="button"
            onClick={onDismiss}
            aria-label={t('clipboardOffer.dismiss')}
            title={t('clipboardOffer.dismiss')}
            className="flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-ink-3 hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
          >
            <X className="h-3.5 w-3.5" aria-hidden="true" />
          </button>
        </div>
      )}
    </div>
  );
}
