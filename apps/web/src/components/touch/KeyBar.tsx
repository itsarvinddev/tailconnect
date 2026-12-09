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

/**
 * On-screen key bar for touch devices: latching modifiers, arrows, and a few
 * one-tap shortcuts. Latched modifiers apply to the next key tap and then
 * release, which is what makes Ctrl/Alt/⌘ reachable without a hardware keyboard.
 */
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
      className="absolute bottom-24 left-1/2 z-30 flex max-w-[92%] -translate-x-1/2 items-center gap-1.5 overflow-x-auto rounded-2xl border border-slate-700/80 bg-slate-900/90 px-2 py-1.5 shadow-lg backdrop-blur"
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
          className="shrink-0 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs font-medium text-slate-200 active:border-sky-500 active:bg-sky-500/20"
        >
          {key.label}
        </button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-slate-700" />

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
            className={`shrink-0 rounded-lg border px-2.5 py-1.5 text-xs font-semibold transition ${
              latched
                ? 'border-sky-400 bg-sky-500/25 text-sky-100'
                : 'border-slate-700 bg-slate-950 text-slate-300'
            }`}
          >
            {modifierLabel(mod, platform)}
          </button>
        );
      })}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-slate-700" />

      {combos.map((combo) => (
        <button
          key={combo.label}
          type="button"
          onPointerDown={(event) => {
            event.preventDefault();
            onKeyTap(combo.code, combo.mods);
          }}
          className="shrink-0 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs font-medium text-slate-200 active:border-sky-500 active:bg-sky-500/20"
        >
          {combo.label}
        </button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-slate-700" />

      <button
        type="button"
        aria-label={t('touch.keys.keyboard')}
        onPointerDown={(event) => {
          event.preventDefault();
          onShowKeyboard();
        }}
        className="shrink-0 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs font-medium text-slate-200 active:border-sky-500 active:bg-sky-500/20"
      >
        ⌨
      </button>
      <button
        type="button"
        aria-label={t('touch.keys.hide')}
        onPointerDown={(event) => {
          event.preventDefault();
          onHide();
        }}
        className="shrink-0 rounded-lg border border-slate-700 bg-slate-950 px-2.5 py-1.5 text-xs font-medium text-slate-400 active:text-slate-200"
      >
        ✕
      </button>
    </div>
  );
}

export { MODIFIER_CODE };
