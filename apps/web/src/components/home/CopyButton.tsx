import { Check, Copy } from 'lucide-react';
import { type ReactNode, useEffect, useState } from 'react';
import { useHostI18n } from '../../lib/i18n';
import { Button } from '../ui/Button';

interface CopyButtonProps {
  value: string;
  label?: string;
  icon?: ReactNode;
  className?: string;
}

export function CopyButton({ value, label, icon, className }: CopyButtonProps) {
  const { t } = useHostI18n();
  const [result, setResult] = useState<'copied' | 'denied'>();
  useEffect(() => {
    if (!result) return;
    const timer = window.setTimeout(() => setResult(undefined), result === 'copied' ? 1800 : 5000);
    return () => window.clearTimeout(timer);
  }, [result]);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(value);
      setResult('copied');
    } catch {
      setResult('denied');
    }
  };
  return (
    <>
      <Button
        onClick={copy}
        variant={label ? 'quiet' : 'ghost'}
        iconOnly={!label}
        aria-label={result === 'copied' ? t('common.copied') : (label ?? t('common.copy'))}
        className={className}
        icon={result === 'copied' ? <Check size={16} /> : (icon ?? <Copy size={16} />)}
      >
        {label && (result === 'copied' ? t('common.copied') : label)}
      </Button>
      {result === 'denied' && (
        <p
          role="alert"
          data-selectable
          className="col-span-full basis-full break-all text-[13px] text-danger-text"
        >
          {t('host.clipboardDenied')} {value}
        </p>
      )}
    </>
  );
}
