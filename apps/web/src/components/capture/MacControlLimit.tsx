import type { MacControlLimit as Limit } from '../../lib/hostServices';
import { useHostI18n } from '../../lib/i18n';

export function MacControlLimit({ limit }: { limit: Limit }) {
  const { t } = useHostI18n();
  if (limit === 'unavailable')
    return <span title={t('session.inputUnavailable')}>{t('host.controlUnavailable')}</span>;
  if (limit === 'unlock')
    return <span title={t('host.remoteUnlockDescription')}>{t('host.remoteUnlockActive')}</span>;
  return <span title={t('host.macLockDescription')}>{t('host.pointerActive')}</span>;
}
