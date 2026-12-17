import type { ButtonHTMLAttributes, ReactNode } from 'react';

export type ButtonVariant = 'primary' | 'quiet' | 'ghost' | 'danger';
export type ButtonSize = 'sm' | 'md' | 'lg';

const VARIANT: Record<ButtonVariant, string> = {
  primary:
    'bg-accent text-accent-ink shadow-control hover:bg-accent-hover active:translate-y-px disabled:hover:bg-accent',
  quiet:
    'bg-surface-hover text-ink hover:bg-surface-active active:translate-y-px disabled:hover:bg-surface-hover',
  ghost: 'text-ink-2 hover:bg-surface-hover hover:text-ink',
  danger:
    'bg-danger text-danger-ink shadow-control hover:brightness-110 active:translate-y-px disabled:hover:brightness-100',
};

const SIZE: Record<ButtonSize, string> = {
  sm: 'h-8 gap-1.5 px-3 text-[13px]',
  md: 'h-10 gap-2 px-4 text-sm',
  lg: 'h-12 gap-2.5 px-6 text-[15px]',
};

const ICON_ONLY: Record<ButtonSize, string> = {
  sm: 'h-8 w-8',
  md: 'h-10 w-10',
  lg: 'h-12 w-12',
};

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  icon?: ReactNode;
  iconOnly?: boolean;
  block?: boolean;
}

export function buttonClass({
  variant = 'quiet',
  size = 'md',
  iconOnly = false,
  block = false,
  className = '',
}: Pick<ButtonProps, 'variant' | 'size' | 'iconOnly' | 'block' | 'className'> = {}): string {
  return [
    'inline-flex shrink-0 select-none items-center justify-center whitespace-nowrap rounded-full font-semibold',
    'transition-[background-color,color,filter,transform] duration-150 ease-out',
    'disabled:cursor-not-allowed disabled:opacity-50',
    VARIANT[variant],
    iconOnly ? ICON_ONLY[size] : SIZE[size],
    block ? 'w-full' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');
}

export function Button({
  variant,
  size,
  icon,
  iconOnly,
  block,
  className,
  type = 'button',
  children,
  ...rest
}: ButtonProps) {
  return (
    <button
      type={type}
      className={buttonClass({ variant, size, iconOnly, block, className })}
      {...rest}
    >
      {icon}
      {children}
    </button>
  );
}
