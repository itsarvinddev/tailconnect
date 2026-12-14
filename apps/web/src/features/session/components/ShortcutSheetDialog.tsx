import { t } from '../../../lib/i18n';
import { SessionDialog } from './SessionPanel';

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
    <SessionDialog lightDismiss title={t('shortcuts.title')} onClose={onClose}>
      {sections.map((section) => (
        <section key={section.title}>
          <h3 className="font-semibold">{section.title}</h3>
          <dl className="divide-y divide-line">
            {section.rows.map((row) => (
              <div
                key={row.label}
                className="flex flex-wrap items-center justify-between gap-2 py-1.5"
              >
                <dt className="text-ink-2">{row.label}</dt>
                <dd className="flex gap-1">
                  {row.keys.map((key) => (
                    <kbd key={key} className="rounded-full bg-inset px-2 py-1 text-[13px]">
                      {key}
                    </kbd>
                  ))}
                </dd>
              </div>
            ))}
          </dl>
        </section>
      ))}
      <p className="text-[13px] text-ink-3">{t('shortcuts.note')}</p>
    </SessionDialog>
  );
}
