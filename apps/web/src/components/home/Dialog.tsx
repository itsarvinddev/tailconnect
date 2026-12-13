import { X } from 'lucide-react';
import { type ReactNode, useLayoutEffect, useRef } from 'react';
import { useHostI18n } from '../../lib/i18n';
import { Button } from '../ui/Button';

interface DialogProps {
  title: string;
  children: ReactNode;
  onClose: () => void;
  wide?: boolean;
  anchor?: HTMLElement;
}

/** Native modal focus containment, Escape dismissal and focus restoration. */
export function Dialog({ title, children, onClose, wide, anchor }: DialogProps) {
  const { t } = useHostI18n();
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    dialog.showModal();
    dialog.querySelector<HTMLInputElement>('input:not([type=checkbox])')?.focus();
    if (anchor) {
      const place = () => {
        const rect = anchor.getBoundingClientRect();
        if (window.innerWidth < 768) {
          dialog.style.cssText = '';
          return;
        }
        dialog.style.margin = '0';
        dialog.style.left = `${Math.min(rect.right + 12, window.innerWidth - dialog.offsetWidth - 16)}px`;
        dialog.style.top = `${Math.max(16, Math.min(rect.top, window.innerHeight - dialog.offsetHeight - 16))}px`;
      };
      const observer = new ResizeObserver(place);
      observer.observe(dialog);
      window.addEventListener('resize', place);
      place();
      return () => {
        observer.disconnect();
        window.removeEventListener('resize', place);
        dialog.close();
      };
    }
    return () => dialog.close();
  }, [anchor]);
  return (
    <dialog
      ref={ref}
      aria-label={title}
      onCancel={onClose}
      onPointerDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
      className={`m-auto max-h-[calc(100dvh-2rem)] w-[calc(100%-2rem)] overflow-auto rounded-card bg-surface text-sm text-ink shadow-dock ${wide ? 'max-w-2xl' : 'max-w-md'} ${anchor ? 'backdrop:bg-transparent' : 'backdrop:bg-stage/60'}`}
    >
      <div className="space-y-5 p-5 [overflow-wrap:anywhere] sm:p-6">
        <div className="flex items-center justify-between gap-3">
          <h2 className="font-display text-[22px] font-bold leading-tight">{title}</h2>
          <Button variant="ghost" iconOnly aria-label={t('common.close')} onClick={onClose}>
            <X size={18} />
          </Button>
        </div>
        {children}
      </div>
    </dialog>
  );
}
