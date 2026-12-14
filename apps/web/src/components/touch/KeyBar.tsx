import {
  ArrowDown,
  ArrowLeft,
  ArrowRight,
  ArrowUp,
  CornerDownLeft,
  Delete,
  Keyboard,
  X,
} from 'lucide-react';
import { t } from '../../lib/i18n';
import { Button } from '../ui/Button';
import { combosFor, type HostPlatform, type ModifierId, modifierLabel } from './keyLabels';

export type { HostPlatform, ModifierId } from './keyLabels';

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

const KEY_BUTTONS = [
  { label: 'Esc', code: 'Escape', title: 'touch.keys.escape' },
  { label: 'Tab', code: 'Tab', title: 'touch.keys.tab' },
  { label: '↑', code: 'ArrowUp', icon: ArrowUp },
  { label: '↓', code: 'ArrowDown', icon: ArrowDown },
  { label: '←', code: 'ArrowLeft', icon: ArrowLeft },
  { label: '→', code: 'ArrowRight', icon: ArrowRight },
  { label: '⏎', code: 'Enter', title: 'touch.keys.enter', icon: CornerDownLeft },
  { label: '⌫', code: 'Backspace', title: 'touch.keys.backspace', icon: Delete },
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
      data-chrome
      className="ta-glass absolute bottom-[calc(var(--dock-offset)+9rem)] left-1/2 z-30 flex max-w-[94%] -translate-x-1/2 items-center gap-1 overflow-x-auto overscroll-contain rounded-full p-2 [scrollbar-width:none]"
    >
      {KEY_BUTTONS.map((key) => (
        <Button
          key={key.code}
          aria-label={key.title ? t(key.title) : key.label}
          onPointerDown={(event) => {
            event.preventDefault();
            onKeyTap(key.code, modifiers);
          }}
          variant="ghost"
          className="min-h-11 min-w-11 px-2!"
        >
          {key.icon ? <key.icon size={18} /> : key.title ? t(key.title) : key.label}
        </Button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      {MODIFIER_ORDER.map((mod) => {
        const latched = modifiers.includes(mod);
        return (
          <Button
            key={mod}
            aria-pressed={latched}
            aria-label={t(`touch.modifiers.${mod}`)}
            onPointerDown={(event) => {
              event.preventDefault();
              onToggleModifier(mod);
            }}
            variant="ghost"
            className={`min-h-11 min-w-11 px-2! ${latched ? 'bg-accent-soft text-accent-text!' : ''}`}
          >
            {modifierLabel(mod, platform)}
          </Button>
        );
      })}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      {combos.map((combo) => (
        <Button
          key={combo.label}
          onPointerDown={(event) => {
            event.preventDefault();
            onKeyTap(combo.code, combo.mods);
          }}
          variant="ghost"
          className="min-h-11 min-w-11 px-2!"
        >
          {combo.label}
        </Button>
      ))}

      <span className="mx-0.5 h-5 w-px shrink-0 bg-line-strong" />

      <Button
        aria-label={t('touch.keys.keyboard')}
        onPointerDown={(event) => {
          event.preventDefault();
          onShowKeyboard();
        }}
        variant="quiet"
        iconOnly
        className="size-11!"
      >
        <Keyboard className="size-4" aria-hidden="true" />
      </Button>
      <Button
        aria-label={t('touch.keys.hide')}
        onPointerDown={(event) => {
          event.preventDefault();
          onHide();
        }}
        variant="ghost"
        iconOnly
        className="size-11!"
      >
        <X className="size-4" aria-hidden="true" />
      </Button>
    </div>
  );
}

export { MODIFIER_CODE };
