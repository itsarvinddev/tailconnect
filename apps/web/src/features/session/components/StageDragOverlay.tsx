import { FileUp } from 'lucide-react';
import type React from 'react';

export interface StageDragOverlayProps {
  visible: boolean;
  isHost: boolean;
  transferDestinations: string[];
  dropDestination: string;
  onSelectDestination: (dest: string) => void;
  onDropFiles: (e: React.DragEvent, destination?: string) => void;
}

export function formatDropDestinationLabel(dest: string): string {
  if (dest === 'downloads') return 'Downloads';
  if (dest === 'desktop') return 'Desktop';
  return 'Clipboard';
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
}: StageDragOverlayProps) {
  if (!visible) return null;
  return (
    <div className="pointer-events-none absolute inset-0 z-40 flex flex-col items-center justify-center gap-4 bg-black/75 backdrop-blur-xs">
      <div className="flex flex-col items-center gap-2 rounded-lg border border-dashed border-accent bg-accent-soft px-8 py-6 text-center">
        <FileUp className="h-7 w-7 text-[#B8C8FF]" />
        <p className="text-sm font-semibold text-white">Drop files or folders to share</p>
        <p className="font-mono text-[11px] text-[#B4BCCB]">Resumable HTTPS · SHA-256 verified</p>
      </div>
      {!isHost && transferDestinations.length > 0 && (
        <fieldset
          aria-label="Drop destination"
          className="pointer-events-auto flex items-center gap-2 rounded-full border border-line bg-surface/90 px-2 py-1.5"
        >
          {transferDestinations.map((dest) => (
            <button
              key={dest}
              type="button"
              aria-pressed={dropDestination === dest}
              onClick={() => onSelectDestination(dest)}
              onDragEnter={(e) => {
                e.preventDefault();
                onSelectDestination(dest);
              }}
              onDragOver={(e) => e.preventDefault()}
              onDrop={(e) => onDropFiles(e, dest)}
              className={`rounded-full px-3 py-1 text-xs font-medium transition ${
                dropDestination === dest ? 'bg-accent text-white' : 'text-ink-2 hover:bg-surface-2'
              }`}
            >
              {formatDropDestinationLabel(dest)}
            </button>
          ))}
        </fieldset>
      )}
    </div>
  );
}
