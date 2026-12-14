import { X } from 'lucide-react';
import { type ReactNode, useLayoutEffect, useRef } from 'react';
import { Button } from '../../../components/ui/Button';
import { t } from '../../../lib/i18n';

interface PanelProps {
  title: string;
  onClose: () => void;
  children: ReactNode;
}

export function SessionPanel({ title, onClose, children }: PanelProps) {
  const panel = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    const opener = document.activeElement;
    const root = panel.current;
    root?.querySelector('button')?.focus({ preventScroll: true });
    return () => {
      if (
        opener instanceof HTMLElement &&
        opener.isConnected &&
        root?.contains(document.activeElement)
      ) {
        opener.focus({ preventScroll: true });
      }
    };
  }, []);
  return (
    <aside
      ref={panel}
      data-touch-ui
      aria-label={title}
      className="absolute inset-0 z-40 flex min-h-0 flex-col overflow-hidden bg-surface text-sm text-ink shadow-dock [overflow-wrap:anywhere] sm:inset-auto sm:top-4 sm:right-4 sm:bottom-32 sm:w-[360px] sm:rounded-card"
    >
      <div className="flex shrink-0 items-center justify-between gap-2 px-5 py-3">
        <h2 className="font-display text-xl font-bold tabular-nums">{title}</h2>
        <Button
          variant="ghost"
          iconOnly
          aria-label={t('common.close')}
          title={t('common.close')}
          onClick={onClose}
        >
          <X size={20} />
        </Button>
      </div>
      {children}
    </aside>
  );
}

// Native modal focus containment also works inside the browser fullscreen element.
export function SessionDialog({
  title,
  onClose,
  children,
  lightDismiss = false,
}: PanelProps & { lightDismiss?: boolean }) {
  const dialog = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const el = dialog.current;
    el?.showModal();
    return () => el?.close();
  }, []);
  return (
    <dialog
      data-touch-ui
      ref={dialog}
      closedby={lightDismiss ? 'any' : 'closerequest'}
      aria-label={title}
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
      className="m-auto max-h-[95dvh] w-[min(420px,92vw)] space-y-4 overflow-y-auto rounded-card bg-surface p-6 text-sm text-ink shadow-dock backdrop:bg-stage/70"
    >
      <div className="flex items-center justify-between gap-2">
        <h2 className="font-display text-xl font-bold tabular-nums">{title}</h2>
        <Button
          variant="ghost"
          iconOnly
          aria-label={t('common.close')}
          title={t('common.close')}
          onClick={onClose}
        >
          <X size={18} />
        </Button>
      </div>
      {children}
    </dialog>
  );
}
