import { Check, Copy, X } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import { generateQRMatrix, qrMatrixToSVG } from '../../../lib/qrcode';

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
    <div
      role="dialog"
      aria-modal="true"
      aria-label="Session QR Code"
      className="fixed inset-0 z-50 flex items-center justify-center p-4"
    >
      <button
        type="button"
        aria-label="Close QR dialog"
        onClick={onClose}
        className="absolute inset-0 bg-black/70 backdrop-blur-xs"
      />
      <div className="ta-dock-shadow relative z-10 w-full max-w-sm space-y-4 rounded-xl border border-line-strong bg-rail p-5">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold text-ink">Scan to Join Session</h3>
          <button
            type="button"
            onClick={onClose}
            className="rounded p-1 text-ink-3 hover:bg-surface hover:text-ink"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {shareIpUrl && (
          <div className="grid grid-cols-2 gap-1 rounded-md border border-line bg-inset p-0.5 text-xs">
            <button
              type="button"
              onClick={() => setQrMode('dns')}
              className={`h-7 rounded-[4px] font-medium transition ${
                qrMode === 'dns' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
              }`}
            >
              MagicDNS (HTTPS)
            </button>
            <button
              type="button"
              onClick={() => setQrMode('ip')}
              className={`h-7 rounded-[4px] font-medium transition ${
                qrMode === 'ip' ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
              }`}
            >
              Direct IP
            </button>
          </div>
        )}

        <div className="flex justify-center rounded-lg border border-line bg-white p-4">
          {qrSvg ? (
            <svg
              viewBox={`0 0 ${qrSvg.viewBoxSize} ${qrSvg.viewBoxSize}`}
              className="h-52 w-52"
              shapeRendering="crispEdges"
              role="img"
              aria-label="Session invite QR code"
            >
              <rect width={qrSvg.viewBoxSize} height={qrSvg.viewBoxSize} fill="#ffffff" />
              <path d={qrSvg.path} fill="#0a0b0d" />
            </svg>
          ) : (
            <p className="py-12 text-xs text-ink-3">URL too long for QR code</p>
          )}
        </div>

        {requirePin ? (
          <div className="flex items-center justify-between border-y border-line py-2 text-xs">
            <span className="text-ink-2">Join Code</span>
            <div className="flex items-center gap-2">
              <span className="font-mono text-base font-semibold tracking-widest text-ink">
                {formattedPin}
              </span>
              <button
                type="button"
                onClick={() => onCopy('qr-pin', rawPin)}
                className="inline-flex h-6 items-center gap-1 rounded border border-line-strong bg-surface px-2 text-[11px] font-medium text-ink-2 hover:text-ink"
              >
                {copiedKey === 'qr-pin' ? (
                  <Check className="h-3 w-3 text-live-text" />
                ) : (
                  <Copy className="h-3 w-3" />
                )}
                {copiedKey === 'qr-pin' ? 'Copied' : 'Copy Code'}
              </button>
            </div>
          </div>
        ) : (
          <div className="flex items-center justify-between border-y border-line py-2 text-xs">
            <span className="text-ink-2">Join Code</span>
            <span className="font-medium text-warn-text">Not required (link only)</span>
          </div>
        )}

        <div className="flex items-center gap-2">
          <input
            type="text"
            readOnly
            value={activeQrUrl}
            className="h-8 flex-1 truncate rounded-md border border-line-strong bg-inset px-2.5 font-mono text-[11px] text-ink-2"
          />
          <button
            type="button"
            onClick={() => onCopy('qr-url', activeQrUrl)}
            className="ta-primary-shadow inline-flex h-8 items-center gap-1 rounded-md bg-accent px-3 text-xs font-medium text-accent-ink hover:bg-accent-hover"
          >
            {copiedKey === 'qr-url' ? (
              <Check className="h-3.5 w-3.5" />
            ) : (
              <Copy className="h-3.5 w-3.5" />
            )}
            {copiedKey === 'qr-url' ? 'Copied' : 'Copy'}
          </button>
        </div>
      </div>
    </div>
  );
}
