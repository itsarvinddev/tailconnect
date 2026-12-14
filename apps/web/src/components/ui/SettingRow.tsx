import type { ReactNode } from 'react';

export const fieldClass =
  'h-10 pointer-coarse:min-h-11 min-w-0 max-w-full rounded-full bg-inset border border-line-strong px-4 text-sm text-ink placeholder:text-ink-3';
export const settingsContentClass =
  '@container min-w-0 text-sm text-ink [overflow-wrap:anywhere] [&_button]:max-w-full [&_button]:whitespace-normal [&_button]:h-auto [&_button]:min-h-10 pointer-coarse:[&_button]:min-h-11 motion-reduce:[&_button]:transition-none [&_button:disabled:not([role=switch])]:opacity-100 [&_button:disabled:not([role=switch])]:bg-inset [&_button:disabled:not([role=switch])]:text-ink-3';
export const panelClass = `${settingsContentClass} rounded-card bg-surface px-5 py-5 sm:px-7 sm:py-6 shadow-card`;
export const panelTitleClass = 'font-display text-[22px] font-bold leading-tight text-ink';

export function SettingsGroup({
  title,
  action,
  children,
  embedded = false,
}: {
  title: string;
  action?: ReactNode;
  children: ReactNode;
  embedded?: boolean;
}) {
  const Heading = embedded ? 'h3' : 'h2';
  return (
    <section
      className={embedded ? 'not-first:border-t not-first:border-line not-first:pt-5' : panelClass}
    >
      <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
        <Heading className={embedded ? 'font-display text-lg font-bold' : panelTitleClass}>
          {title}
        </Heading>
        {action}
      </div>
      <div className="space-y-4">{children}</div>
    </section>
  );
}

export function SettingRow({
  title,
  description,
  children,
  stacked = false,
}: {
  title: ReactNode;
  description?: ReactNode;
  children?: ReactNode;
  stacked?: boolean;
}) {
  return (
    <div
      className={`flex flex-col items-start gap-2.5 not-first:border-t not-first:border-line not-first:pt-4 ${stacked ? '' : '@lg:flex-row @lg:items-center @lg:justify-between @lg:gap-5'}`}
    >
      <div className="min-w-0">
        <div className="text-[15px] font-semibold leading-snug text-ink">{title}</div>
        {description && (
          <div className="mt-1 max-w-[72ch] text-sm leading-relaxed text-ink-2">{description}</div>
        )}
      </div>
      {children && (
        <div className={stacked ? 'w-full' : 'max-w-full shrink-0 @lg:max-w-[60%]'}>{children}</div>
      )}
    </div>
  );
}
