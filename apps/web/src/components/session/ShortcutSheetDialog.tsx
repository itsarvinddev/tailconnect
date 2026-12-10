import { Keyboard, X } from 'lucide-react';
import { t } from '../../lib/i18n';

export interface ShortcutSheetDialogProps {
  open: boolean;
  isHost: boolean;
  onClose: () => void;
}

interface ShortcutRow {
  keys: string[];
  label: string;
}

/**
 * Clean, zero-clutter keyboard shortcuts reference modal (`?`).
 * Automatically disabled whenever remote HID keyboard control or a text field
 * has focus so typing is never intercepted.
 */
export function ShortcutSheetDialog({ open, isHost, onClose }: ShortcutSheetDialogProps) {
  if (!open) return null;

  const sections: Array<{ title: string; rows: ShortcutRow[] }> = [
    {
      title: t('shortcuts.groupMeet'),
      rows: [
        { keys: ['Space'], label: t('shortcuts.ptt') },
        { keys: ['M'], label: t('shortcuts.mic') },
        { keys: ['V'], label: t('shortcuts.cam') },
      ],
    },
    {
      title: t('shortcuts.groupStage'),
      rows: [
        { keys: ['1', '2', '3'], label: t('shortcuts.stageViews') },
        { keys: ['L'], label: t('annotate.laser') },
        { keys: ['D'], label: t('annotate.draw') },
        { keys: ['R'], label: t('record.start') },
        { keys: ['S'], label: t('shot.capture') },
        { keys: ['F'], label: t('session.fullscreen') },
        ...(!isHost ? [{ keys: ['H'], label: t('shortcuts.hud') }] : []),
      ],
    },
    {
      title: t('shortcuts.groupSafety'),
      rows: [
        ...(isHost
          ? [{ keys: ['Ctrl', 'Alt', 'Shift', '⌫'], label: t('shortcuts.panicCut') }]
          : []),
        { keys: ['?'], label: t('shortcuts.title') },
        { keys: ['Esc'], label: t('shortcuts.escape') },
      ],
    },
  ];

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={t('shortcuts.title')}
      className="fixed inset-0 z-50 flex items-center justify-center p-4"
    >
      <button
        type="button"
        aria-label="Close shortcuts dialog"
        onClick={onClose}
        className="absolute inset-0 bg-black/70 backdrop-blur-xs"
      />
      <div className="ta-dock-shadow relative z-10 w-full max-w-md space-y-4 rounded-xl border border-line-strong bg-rail p-5">
        <div className="flex items-center justify-between border-b border-line pb-3">
          <div className="flex items-center gap-2">
            <Keyboard className="h-4 w-4 text-accent-text" />
            <h3 className="text-sm font-semibold text-ink">{t('shortcuts.title')}</h3>
          </div>
          <button
            type="button"
            aria-label="Close shortcuts dialog"
            onClick={onClose}
            className="rounded p-1 text-ink-3 hover:bg-surface hover:text-ink"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="space-y-4">
          {sections.map((section) => (
            <div key={section.title} className="space-y-1.5">
              <p className="text-[11px] font-medium text-ink-3">{section.title}</p>
              <div className="divide-y divide-line border-y border-line text-xs">
                {section.rows.map((row) => (
                  <div key={row.label} className="flex items-center justify-between gap-3 py-1.5">
                    <span className="text-ink-2">{row.label}</span>
                    <span className="flex shrink-0 items-center gap-1">
                      {row.keys.map((k) => (
                        <kbd
                          key={k}
                          className="rounded border border-line-strong bg-surface px-1.5 py-0.5 font-mono text-[10.5px] font-medium text-ink"
                        >
                          {k}
                        </kbd>
                      ))}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          ))}
        </div>

        <p className="text-[11px] leading-relaxed text-ink-3">{t('shortcuts.note')}</p>
      </div>
    </div>
  );
}
