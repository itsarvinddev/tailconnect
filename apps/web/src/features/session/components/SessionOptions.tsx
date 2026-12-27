import type { Room } from '@tailconnect/protocol';
import {
  Activity,
  ArrowLeft,
  Check,
  Copy,
  Globe,
  Keyboard,
  Languages,
  Link2,
  Lock,
  LockOpen,
  Monitor,
  PanelRight,
  QrCode,
  Settings,
  ShieldCheck,
  Video,
} from 'lucide-react';
import { type LocaleCode, useI18n } from '../../../lib/i18n';
import { type ThemePreference, useTheme } from '../../../lib/theme';
import type { DrawerTab } from '../sessionHelpers';
import { Action } from './FloatingControlDock';

interface Options {
  hostRoom: Room | null;
  isHost: boolean;
  isDirectRemote: boolean;
  onRestoreCamera?: () => void;
  onBackHome?: () => void;
  requirePin: boolean;
  togglingPin: boolean;
  formattedPin: string;
  copiedKey: string | null;
  shareUrl: string;
  shareIpUrl: string | null;
  isPublicFunnelRoom: boolean;
  canEnablePublicFunnel: boolean;
  enablingFunnel: boolean;
  meetCount: number;
  onCopy: (key: string, text: string) => void;
  onToggleRequirePin: () => void;
  onEnablePublicFunnel: () => void;
  onOpenQr: () => void;
  onOpen: (tab: DrawerTab) => void;
  onToggleShortcuts: () => void;
  onToggleInspector: () => void;
}

export function SessionOptions({
  hostRoom,
  isHost,
  isDirectRemote,
  onRestoreCamera,
  onBackHome,
  requirePin,
  togglingPin,
  formattedPin,
  copiedKey,
  shareUrl,
  shareIpUrl,
  isPublicFunnelRoom,
  canEnablePublicFunnel,
  enablingFunnel,
  meetCount,
  onCopy,
  onToggleRequirePin,
  onEnablePublicFunnel,
  onOpenQr,
  onOpen,
  onToggleShortcuts,
  onToggleInspector,
}: Options) {
  const { t, locale, locales, labels, setLocale } = useI18n();
  const { preference, setPreference } = useTheme();
  return (
    <div className="mb-2 space-y-1">
      {onBackHome && <Action menu icon={ArrowLeft} label={t('call.back')} onClick={onBackHome} />}
      {isHost && hostRoom && !isDirectRemote && (
        <>
          {requirePin && (
            <Action
              menu
              selectable
              icon={copiedKey === 'pin' ? Check : Copy}
              label={
                copiedKey === 'pin'
                  ? t('common.copied')
                  : t('call.copyCode', { code: formattedPin })
              }
              onClick={() => onCopy('pin', hostRoom.pin ?? '')}
            />
          )}
          <Action
            menu
            icon={requirePin ? Lock : LockOpen}
            active={requirePin}
            label={t('call.requireCode')}
            disabled={togglingPin}
            hint={togglingPin ? t('common.loading') : undefined}
            onClick={onToggleRequirePin}
          />
          <Action
            menu
            icon={isPublicFunnelRoom ? Globe : Link2}
            label={t(
              copiedKey === 'link'
                ? 'share.copiedLink'
                : isPublicFunnelRoom
                  ? 'call.publicLink'
                  : 'share.copyLink',
            )}
            onClick={() => onCopy('link', shareUrl)}
          />
          {canEnablePublicFunnel && (
            <Action
              menu
              icon={Globe}
              disabled={enablingFunnel}
              label={t(enablingFunnel ? 'common.loading' : 'call.goPublic')}
              onClick={onEnablePublicFunnel}
            />
          )}
          {shareIpUrl && (
            <Action
              menu
              icon={Copy}
              label={t(copiedKey === 'ip-link' ? 'share.copiedIp' : 'share.ipLink')}
              onClick={() => onCopy('ip-link', shareIpUrl)}
            />
          )}
          <Action menu icon={QrCode} label={t('share.qr')} onClick={onOpenQr} />
        </>
      )}
      <Action menu icon={Activity} label={t('hud.title')} onClick={() => onOpen('stats')} />
      {onRestoreCamera && (
        <Action menu icon={Video} label={t('call.showCamera')} onClick={onRestoreCamera} />
      )}
      <Action
        menu
        icon={Video}
        label={t('meet.devices')}
        badge={meetCount}
        onClick={() => onOpen('meet')}
      />
      {isHost && (
        <>
          <Action menu icon={Monitor} label={t('call.capture')} onClick={() => onOpen('capture')} />
          <Action
            menu
            icon={Settings}
            label={t('call.displays')}
            onClick={() => onOpen('displays')}
          />
          <Action
            menu
            icon={ShieldCheck}
            label={t('call.services')}
            onClick={() => onOpen('services')}
          />
        </>
      )}
      <Action menu icon={PanelRight} label={t('call.activity')} onClick={onToggleInspector} />
      <Action menu icon={Keyboard} label={t('shortcuts.title')} onClick={onToggleShortcuts} />
      <div className="flex flex-wrap items-center gap-2 px-4 py-1">
        <Languages size={18} />
        <select
          aria-label={t('common.language')}
          value={locale}
          onChange={(e) => setLocale(e.target.value as LocaleCode)}
          className="min-w-0 flex-1 rounded-full bg-inset px-2"
        >
          {locales.map((code) => (
            <option key={code} value={code}>
              {labels[code]}
            </option>
          ))}
        </select>
        <select
          aria-label={t('call.theme')}
          value={preference}
          onChange={(e) => setPreference(e.target.value as ThemePreference)}
          className="min-w-0 flex-1 rounded-full bg-inset px-2"
        >
          {(['light', 'dark', 'system'] as const).map((mode) => (
            <option key={mode} value={mode}>
              {t(`call.${mode}`)}
            </option>
          ))}
        </select>
      </div>
    </div>
  );
}
