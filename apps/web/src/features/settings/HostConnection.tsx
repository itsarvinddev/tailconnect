import { CopyButton } from '../../components/home/CopyButton';
import { openExternalWithFallback } from '../../components/onboarding/setupChecklist';
import { api } from '../../lib/api';
import { t } from '../../lib/i18n';

export async function openTailnetLink(target?: string) {
  let url = target;
  if (!url) {
    const login = await api.startTailnetLogin();
    if (login.ready) return;
    if (!login.auth_url) throw new Error(t('home.tryAgain'));
    url = login.auth_url;
  }
  await openExternalWithFallback(url, {
    hostname: window.location.hostname,
    openViaHost: api.openExternalURL,
    openWindow: (href) => window.open(href, '_blank', 'noopener,noreferrer'),
  });
}

export function CopyAddress({ value }: { value: string }) {
  return (
    <fieldset
      aria-label={value}
      className="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 text-sm text-ink-2"
    >
      <span data-selectable className="min-w-0 flex-1 tabular-nums [overflow-wrap:anywhere]">
        {value}
      </span>
      <CopyButton value={value} className="size-11! rounded-xl!" />
    </fieldset>
  );
}
