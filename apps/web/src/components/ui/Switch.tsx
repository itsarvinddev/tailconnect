import { LoaderCircle } from 'lucide-react';
import { Button } from './Button';

interface SwitchProps {
  label: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  busy?: boolean;
}

export function Switch({ label, checked, onChange, disabled, busy }: SwitchProps) {
  return (
    <Button
      variant="ghost"
      iconOnly
      role="switch"
      aria-label={label}
      aria-checked={checked}
      aria-busy={busy}
      disabled={disabled || busy}
      onClick={() => onChange(!checked)}
      className="w-12! hover:bg-transparent! pointer-coarse:min-h-11 motion-reduce:transition-none"
    >
      <span
        className={`flex h-7 w-12 items-center rounded-full p-1 transition-colors duration-150 ease-out motion-reduce:transition-none ${checked ? 'bg-accent' : 'bg-surface-active ring-1 ring-inset ring-line-strong'}`}
      >
        <span
          className={`grid size-5 place-items-center rounded-full shadow-control transition-transform duration-200 ease-out motion-reduce:transition-none ${checked ? 'translate-x-5 bg-accent-ink text-accent' : 'bg-ink-2 text-surface'}`}
        >
          {busy && <LoaderCircle aria-hidden size={16} className="motion-safe:animate-spin" />}
        </span>
      </span>
    </Button>
  );
}
