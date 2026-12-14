import type { ReactNode } from 'react';
import { Button } from './Button';

interface SegmentedProps<T extends string> {
  label: string;
  options: readonly { id: T; label: string; icon?: ReactNode }[];
  value: T;
  onChange: (value: T) => void;
  disabled?: boolean;
  compact?: boolean;
  className?: string;
}

export function Segmented<T extends string>({
  label,
  options,
  value,
  onChange,
  disabled,
  compact,
  className = '',
}: SegmentedProps<T>) {
  return (
    <fieldset
      aria-label={label}
      className={`inline-flex min-w-0 max-w-full items-stretch rounded-full bg-inset ${className}`}
    >
      {options.map((option) => (
        <Button
          key={option.id}
          disabled={disabled}
          aria-label={option.label}
          aria-pressed={value === option.id}
          variant={value === option.id ? 'primary' : 'ghost'}
          iconOnly={compact}
          icon={option.icon}
          onClick={() => onChange(option.id)}
          className={`pointer-coarse:min-h-11 motion-reduce:transition-none ${compact ? 'pointer-coarse:min-w-11' : 'h-auto! min-h-10 min-w-0 flex-auto! gap-1.5! whitespace-normal! px-3! py-1.5 text-[13px]! leading-tight [overflow-wrap:anywhere]'}`}
        >
          {!compact && option.label}
        </Button>
      ))}
    </fieldset>
  );
}
