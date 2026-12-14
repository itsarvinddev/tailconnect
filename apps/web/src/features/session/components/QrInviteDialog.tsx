import { Check, Copy } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import { Button } from '../../../components/ui/Button';
import { t } from '../../../lib/i18n';
import { generateQRMatrix, qrMatrixToSVG } from '../../../lib/qrcode';
import { SessionDialog } from './SessionPanel';

export interface QrInviteDialogProps {
  open: boolean;
  shareUrl: string;
  shareIpUrl: string | null;
  requirePin: boolean;
  rawPin: string;
  formattedPin: string;
  copiedKey: string | null;
  onCopy: (key: string, text: string) => void;
  onClose: () => void;
}

/**
 * Host QR Invite modal with MagicDNS / Direct IP toggle, join code copy, and Escape dismissal.
 */
export function QrInviteDialog({
  open,
  shareUrl,
  shareIpUrl,
  requirePin,
  rawPin,
  formattedPin,
  copiedKey,
  onCopy,
  onClose,
}: QrInviteDialogProps) {
  const [qrMode, setQrMode] = useState<'dns' | 'ip'>('dns');

  // Close QR modal cleanly on Escape key.
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [open, onClose]);

  const activeQrUrl = qrMode === 'ip' && shareIpUrl ? shareIpUrl : shareUrl;
  const qrSvg = useMemo(() => {
    if (!open || !activeQrUrl) return null;
    try {
      return qrMatrixToSVG(generateQRMatrix(activeQrUrl), 4);
    } catch {
      return null;
    }
  }, [open, activeQrUrl]);

  if (!open) return null;

  return (
    <SessionDialog lightDismiss title={t('share.qrTitle')} onClose={onClose}>
      {shareIpUrl && (
        <div className="flex flex-wrap justify-center gap-2">
          <Button
            aria-pressed={qrMode === 'dns'}
            variant={qrMode === 'dns' ? 'primary' : 'quiet'}
            onClick={() => setQrMode('dns')}
          >
            MagicDNS (HTTPS)
          </Button>
          <Button
            aria-pressed={qrMode === 'ip'}
            variant={qrMode === 'ip' ? 'primary' : 'quiet'}
            onClick={() => setQrMode('ip')}
          >
            {t('share.ipLink')}
          </Button>
        </div>
      )}
      {qrSvg ? (
        <svg
          viewBox={`0 0 ${qrSvg.viewBoxSize} ${qrSvg.viewBoxSize}`}
          data-theme="light"
          className="mx-auto size-52 max-w-full rounded-media bg-surface p-2"
          shapeRendering="crispEdges"
          role="img"
          aria-label={t('share.qr')}
        >
          <path d={qrSvg.path} className="fill-stage" />
        </svg>
      ) : (
        <p className="text-warn-text">{t('call.qrError')}</p>
      )}
      <p className="text-center text-ink-2">{t('share.qrHint')}</p>
      {requirePin ? (
        <div className="flex flex-wrap items-center justify-center gap-3">
          <span data-selectable className="font-display text-4xl font-bold tabular-nums">
            {formattedPin}
          </span>
          <Button
            iconOnly
            aria-label={t('common.copy')}
            title={t('common.copy')}
            onClick={() => onCopy('qr-pin', rawPin)}
          >
            {copiedKey === 'qr-pin' ? <Check size={16} /> : <Copy size={16} />}
          </Button>
        </div>
      ) : (
        <p className="text-center text-ink-2">{t('call.noCode')}</p>
      )}
      <div className="flex items-center gap-2">
        <input
          type="text"
          readOnly
          data-selectable
          aria-label={t('share.copyLink')}
          value={activeQrUrl}
          className="h-11 min-w-0 flex-1 rounded-xl bg-inset px-3 text-ink-2"
        />
        <Button variant="primary" onClick={() => onCopy('qr-url', activeQrUrl)}>
          {t(copiedKey === 'qr-url' ? 'common.copied' : 'common.copy')}
        </Button>
      </div>
    </SessionDialog>
  );
}
