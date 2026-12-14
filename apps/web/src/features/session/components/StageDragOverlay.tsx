import { FileUp } from 'lucide-react';
import type React from 'react';
import { Button } from '../../../components/ui/Button';
import { t } from '../../../lib/i18n';
import type { WindowDropBadge } from '../hooks/useWindowDrop';

export interface StageDragOverlayProps {
  visible: boolean;
  isHost: boolean;
  transferDestinations: string[];
  dropDestination: string;
  onSelectDestination: (dest: string) => void;
  onDropFiles: (e: React.DragEvent, destination?: string) => void;
  /** Window drops are on: keep the host screen visible under the drag. */
  windowDropActive?: boolean;
  windowBadge?: WindowDropBadge | null;
  windowBadgeText?: string;
}

const ZONE_PILLS = new Set(['downloads', 'desktop', 'clipboard']);

export function formatDropDestinationLabel(dest: string): string {
  if (dest === 'downloads') return t('call.downloads');
  if (dest === 'desktop') return t('session.windowDropDesktop');
  return t('call.clipboard');
}

/**
 * Full-stage drag-and-drop overlay (z-40) with host vs guest awareness.
 * Displays the 3-zone destination pills (Downloads / Desktop / Clipboard) for
 * joined viewers whenever the controlled host advertises drop destinations.
 */
export function StageDragOverlay({
  visible,
  isHost,
  transferDestinations,
  dropDestination,
  onSelectDestination,
  onDropFiles,
  windowDropActive = false,
  windowBadge = null,
  windowBadgeText = '',
}: StageDragOverlayProps) {
  if (!visible) return null;
  const pills = transferDestinations.filter((dest) => ZONE_PILLS.has(dest));
  return (
    <div
      className={`pointer-events-none absolute inset-0 z-40 flex flex-col items-center gap-4 ${
        windowDropActive ? 'justify-start bg-stage/20 pt-6' : 'justify-center bg-stage/75'
      }`}
    >
      <div className="flex flex-col items-center gap-2 rounded-card bg-surface shadow-dock px-8 py-6 text-center">
        <FileUp className="size-5 text-accent-text" />
        <p className="text-sm font-semibold text-ink">{t('call.drop')}</p>
        <p className="tabular-nums text-[13px] text-ink-2">HTTPS · SHA-256</p>
      </div>
      {!isHost && pills.length > 0 && (
        <fieldset
          aria-label={t('call.destination')}
          className="pointer-events-auto ta-glass flex max-w-full flex-wrap items-center justify-center gap-2 rounded-card px-2 py-1.5"
        >
          {pills.map((dest) => (
            <Button
              key={dest}
              aria-pressed={dropDestination === dest}
              onClick={() => onSelectDestination(dest)}
              onDragEnter={(e) => {
                e.preventDefault();
                onSelectDestination(dest);
              }}
              onDragOver={(e) => e.preventDefault()}
              onDrop={(e) => onDropFiles(e, dest)}
              variant={dropDestination === dest ? 'primary' : 'ghost'}
            >
              {formatDropDestinationLabel(dest)}
            </Button>
          ))}
        </fieldset>
      )}
      {windowBadge && windowBadgeText && (
        <div
          role="status"
          className="absolute max-w-[16rem] truncate ta-glass rounded-full px-3 py-2 text-sm font-medium text-ink"
          title={windowBadgeText}
          style={{ left: windowBadge.left + 14, top: windowBadge.top + 18 }}
        >
          {windowBadgeText}
        </div>
      )}
    </div>
  );
}
