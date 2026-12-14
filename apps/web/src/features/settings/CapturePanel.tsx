import type { ReactNode } from 'react';
import { panelClass, panelTitleClass } from '../../components/ui/SettingRow';

// Keep the shared capture panels flat and legible in their Settings layout.
export function CapturePanel({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <div
      className={`${panelClass} [&>section]:border-0 [&>section]:p-0 [&>div>div.border]:border-0 [&>div>div.border]:p-0
    [&_p]:text-sm [&_label]:text-sm [&_.text-xs]:text-sm [&_button]:text-sm [&_button]:rounded-full
    [&_button:not([role=switch])]:px-3 [&_button:not([role=switch])]:bg-surface-hover
    [&_input:not([type=checkbox])]:min-h-11 [&_select]:min-h-11 [&_select]:text-sm [&_select]:rounded-full [&_input]:rounded-full
    [&_:is(h3,div:first-child>span.font-semibold)]:font-display [&_:is(h3,div:first-child>span.font-semibold)]:font-bold [&_:is(h3,div:first-child>span.font-semibold)]:text-[22px]`}
    >
      {title && <h2 className={panelTitleClass}>{title}</h2>}
      {children}
    </div>
  );
}
