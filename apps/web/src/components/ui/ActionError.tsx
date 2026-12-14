import { AlertCircle } from 'lucide-react';
import { useHostI18n } from '../../lib/i18n';
import { Button } from './Button';

export function ActionError({
  message,
  detail,
  retry,
}: {
  message: string;
  detail?: unknown;
  retry?: () => void;
}) {
  const { t } = useHostI18n();
  const reason =
    detail instanceof Error ? detail.message : typeof detail === 'string' ? detail : '';
  return (
    <div className="flex flex-wrap items-center gap-3 text-sm text-danger-text" role="alert">
      <AlertCircle size={18} aria-hidden className="shrink-0" />
      <div className="min-w-0 flex-[1_1_12rem] [overflow-wrap:anywhere]" data-selectable>
        <p className="font-medium">{message}</p>
        {reason && reason !== message && <p className="mt-1 text-ink-2">{reason}</p>}
      </div>
      {retry && <Button onClick={retry}>{t('common.retry')}</Button>}
    </div>
  );
}
