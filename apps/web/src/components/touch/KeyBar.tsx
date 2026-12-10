import { Keyboard, X } from 'lucide-react';
import { t } from '../../lib/i18n';

export type ModifierId = 'ctrl' | 'alt' | 'shift' | 'meta';

export type HostPlatform = 'darwin' | 'windows' | 'linux' | 'unknown';

export interface KeyBarProps {
  /** Currently latched modifiers. */
  modifiers: ModifierId[];
  onToggleModifier: (mod: ModifierId) => void;
  /** Presses and releases `code`, holding `mods` around it. */
  onKeyTap: (code: string, mods: ModifierId[]) => void;
  /** Focuses the hidden textarea so the OS soft keyboard appears. */
  onShowKeyboard: () => void;
  onHide: () => void;
  platform?: HostPlatform;
}

const MODIFIER_ORDER: ModifierId[] = ['ctrl', 'alt', 'shift', 'meta'];

const MODIFIER_CODE: Record<ModifierId, string> = {
  ctrl: 'ControlLeft',
  alt: 'AltLeft',
  shift: 'ShiftLeft',
  meta: 'MetaLeft',
};

function modifierLabel(mod: ModifierId, platform: HostPlatform): string {
  if (platform === 'darwin') {
    switch (mod) {
      case 'ctrl':
        return '⌃';
      case 'alt':
        return '⌥';
      case 'shift':
        return '⇧';
      case 'meta':
        return '⌘';
    }
  }
  if (platform === 'windows' && mod === 'meta') return 'Win';
  return t(`touch.modifiers.${mod}`);
}

interface Combo {
  label: string;
  code: string;
  mods: ModifierId[];
}

function combosFor(platform: HostPlatform): Combo[] {
  if (platform === 'darwin') {
    return [
      { label: '⌘C', code: 'KeyC', mods: ['meta'] },
      { label: '⌘V', code: 'KeyV', mods: ['meta'] },
      { label: '⌘Z', code: 'KeyZ', mods: ['meta'] },
      { label: '⌘␣', code: 'Space', mods: ['meta'] },
    ];
  }
  return [
    { label: 'Ctrl+C', code: 'KeyC', mods: ['ctrl'] },
    { label: 'Ctrl+V', code: 'KeyV', mods: ['ctrl'] },
    { label: 'Ctrl+Z', code: 'KeyZ', mods: ['ctrl'] },
    { label: 'Alt+Tab', code: 'Tab', mods: ['alt'] },
  ];
}

const KEY_BUTTONS: Array<{ label: string; code: string; title?: string }> = [
  { label: 'Esc', code: 'Escape', title: 'touch.keys.escape' },
  { label: 'Tab', code: 'Tab', title: 'touch.keys.tab' },
  { label: '↑', code: 'ArrowUp' },
  { label: '↓', code: 'ArrowDown' },
  { label: '←', code: 'ArrowLeft' },
  { label: '→', code: 'ArrowRight' },
  { label: '⏎', code: 'Enter', title: 'touch.keys.enter' },
  { label: '⌫', code: 'Backspace', title: 'touch.keys.backspace' },
];

export function KeyBar({
  modifiers,
  onToggleModifier,
  onKeyTap,
  onShowKeyboard,
  onHide,
  platform = 'unknown',
}: KeyBarProps) {
  const combos = combosFor(platform);

  return (
    <div
      data-touch-ui="true"
      className="ta-dock-shadow absolute bottom-24 left-1/2 z-30 flex max-w-[92%] -translate-x-1/2 items-center gap-1 overflow-x-auto rounded-lg border border-line-strong bg-dock px-2 py-1.5 backdrop-blur-md"
    >
      {KEY_BUTTONS.map((key) => (
        <button
          key={key.code}
          type="button"
          aria-label={key.title ? t(key.title) : key.label}
          onPointerDown={(event) => {
            event.preventDefault();
            onKeyTap(key.code, modifiers);
          }}
          className="shrink-0 rounded-md border border-line-strong bg-surface px-2.5 py-1.5 font-mono text-xs font-medium text-ink active:border-accent active:bg-accent-soft"
        >
          {key.label}
        </button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      {MODIFIER_ORDER.map((mod) => {
        const latched = modifiers.includes(mod);
        return (
          <button
            key={mod}
            type="button"
            aria-pressed={latched}
            aria-label={t(`touch.modifiers.${mod}`)}
            onPointerDown={(event) => {
              event.preventDefault();
              onToggleModifier(mod);
            }}
            className={`shrink-0 rounded-md border px-2.5 py-1.5 text-xs font-semibold transition ${
              latched
                ? 'border-accent bg-accent text-accent-ink'
                : 'border-line-strong bg-surface text-ink-2'
            }`}
          >
            {modifierLabel(mod, platform)}
          </button>
        );
      })}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      {combos.map((combo) => (
        <button
          key={combo.label}
          type="button"
          onPointerDown={(event) => {
            event.preventDefault();
            onKeyTap(combo.code, combo.mods);
          }}
          className="shrink-0 rounded-md border border-line-strong bg-surface px-2.5 py-1.5 font-mono text-xs font-medium text-ink active:border-accent active:bg-accent-soft"
        >
          {combo.label}
        </button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      <button
        type="button"
        aria-label={t('touch.keys.keyboard')}
        onPointerDown={(event) => {
          event.preventDefault();
          onShowKeyboard();
        }}
        className="inline-flex shrink-0 items-center justify-center rounded-md border border-line-strong bg-surface px-2.5 py-1.5 text-ink active:border-accent active:bg-accent-soft"
      >
        <Keyboard className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
      <button
        type="button"
        aria-label={t('touch.keys.hide')}
        onPointerDown={(event) => {
          event.preventDefault();
          onHide();
        }}
        className="inline-flex shrink-0 items-center justify-center rounded-md border border-line-strong bg-surface px-2 py-1.5 text-ink-3 active:text-ink"
      >
        <X className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
    </div>
  );
}

export { MODIFIER_CODE };
