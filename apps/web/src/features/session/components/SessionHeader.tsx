import type { MeetParticipant, Room } from '@tailassist/protocol';
import {
  Activity,
  ArrowLeft,
  Check,
  Copy,
  EyeOff,
  Globe,
  Keyboard,
  Link2,
  Lock,
  LockOpen,
  type Monitor,
  MousePointer2,
  OctagonAlert,
  PanelRight,
  QrCode,
  ShieldCheck,
} from 'lucide-react';
import { LanguageSwitcher } from '../../../components/LanguageSwitcher';
import { ThemeSwitcher } from '../../../components/ThemeSwitcher';
import type { I18n } from '../../../lib/i18n';
import type { DrawerTab, ViewerSessionInfo } from '../sessionHelpers';

export interface InspectorTabDef {
  id: Exclude<DrawerTab, null>;
  label: string;
  badge?: number | boolean;
  icon: typeof Monitor;
}

export interface SessionHeaderProps {
  isHost: boolean;
  isDirectRemote: boolean;
  hostRoom: Room | null;
  viewerSession: ViewerSessionInfo | null;
  onBackHome?: () => void;
  activeSharerId: string;
  activeSharerName: string;
  activeSharerCanControl: boolean;
  isMeSharing: boolean;
  isSomeoneElseSharing: boolean;
  activeRtcConnected: boolean;
  connectionState: string;
  relayed: boolean;
  activeCodecLabel: string;
  activeStreamResLabel: string;
  rttMs: number | null;
  roomMembers: MeetParticipant[];
  otherMembers: MeetParticipant[];
  myCanBeControlled: boolean;
  anyControlGranted: boolean;
  canControl: boolean;
  controlReqSent: boolean;
  hudVisible: boolean;
  requirePin: boolean;
  togglingPin: boolean;
  formattedPin: string;
  copiedKey: string | null;
  shareUrl: string;
  shareIpUrl: string | null;
  isPublicFunnelRoom: boolean;
  canEnablePublicFunnel: boolean;
  enablingFunnel: boolean;
  drawer: DrawerTab;
  shortcutsOpen: boolean;
  inspectorTabs: InspectorTabDef[];
  privacyScreenSupported: boolean;
  privacyScreenEnabled: boolean;
  privacyScreenBusy: boolean;
  privacyScreenHint?: string;
  t: I18n['t'];
  onCopy: (key: string, text: string) => void;
  onToggleRequirePin: () => void;
  onEnablePublicFunnel: () => void;
  onOpenQr: () => void;
  onAllowControlQuick: () => void;
  onPanicCut: () => void;
  onRequestControl: () => void;
  onToggleHud: () => void;
  onTogglePrivacyScreen: () => void;
  onOpenDrawerTab: (tab: Exclude<DrawerTab, null>) => void;
  onToggleShortcuts: () => void;
  onToggleInspector: () => void;
}

/**
 * Slim 44px Studio Title Bar for SessionWorkspace.
 */
export function SessionHeader({
  isHost,
  isDirectRemote,
  hostRoom,
  viewerSession,
  onBackHome,
  activeSharerId,
  activeSharerName,
  activeSharerCanControl,
  isMeSharing,
  isSomeoneElseSharing,
  activeRtcConnected,
  connectionState,
  relayed,
  activeCodecLabel,
  activeStreamResLabel,
  rttMs,
  roomMembers,
  otherMembers,
  myCanBeControlled,
  anyControlGranted,
  canControl,
  controlReqSent,
  hudVisible,
  requirePin,
  togglingPin,
  formattedPin,
  copiedKey,
  shareUrl,
  shareIpUrl,
  isPublicFunnelRoom,
  canEnablePublicFunnel,
  enablingFunnel,
  drawer,
  shortcutsOpen,
  inspectorTabs,
  privacyScreenSupported,
  privacyScreenEnabled,
  privacyScreenBusy,
  privacyScreenHint,
  t,
  onCopy,
  onToggleRequirePin,
  onEnablePublicFunnel,
  onOpenQr,
  onAllowControlQuick,
  onPanicCut,
  onRequestControl,
  onToggleHud,
  onTogglePrivacyScreen,
  onOpenDrawerTab,
  onToggleShortcuts,
  onToggleInspector,
}: SessionHeaderProps) {
  return (
    <header className="flex min-h-11 shrink-0 flex-wrap items-center justify-between gap-2 border-b border-line bg-rail px-3 py-1.5">
      <div className="flex min-w-0 items-center gap-2.5">
        {isHost && onBackHome && (
          <button
            type="button"
            onClick={onBackHome}
            aria-label="Back to Devices"
            title="Back to Devices"
            className="inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface hover:text-ink"
          >
            <ArrowLeft className="h-4 w-4" />
          </button>
        )}
        <span className="truncate text-[13px] font-semibold tracking-tight text-ink">
          {isDirectRemote
            ? `Remote Access · ${viewerSession?.remoteHostLabel || activeSharerName || hostRoom?.title || 'Device'}`
            : (hostRoom?.title ?? 'TailAssist Meeting')}
        </span>
        <span className="hidden h-3.5 w-px bg-line-strong sm:inline-block" aria-hidden="true" />
        <span className="hidden items-center gap-1.5 font-mono text-[11px] text-ink-2 sm:inline-flex">
          <span
            className={`h-1.5 w-1.5 rounded-full ${
              activeSharerId || activeRtcConnected || isHost ? 'bg-live' : 'bg-warn'
            }`}
          />
          {isMeSharing
            ? `Sharing your screen · ${roomMembers.length} in meeting`
            : isSomeoneElseSharing
              ? `${isDirectRemote ? 'Controlling' : 'Viewing'} ${activeSharerName}’s screen${activeCodecLabel ? ` · ${activeCodecLabel}` : ''}${activeStreamResLabel ? ` · ${activeStreamResLabel}` : ''}${rttMs !== null ? ` · ${rttMs}ms` : ''}${relayed ? ` · ${t('session.relay')}` : ''}`
              : isHost || activeRtcConnected
                ? `Meet Call · ${roomMembers.length} ${roomMembers.length === 1 ? 'member' : 'members'}`
                : `${t('session.connecting')} (${connectionState})`}
        </span>
      </div>

      <div className="flex flex-wrap items-center gap-1.5">
        {isHost && hostRoom && !isDirectRemote && (
          <>
            {/* Separate unambiguous Code Copy + Require Code Toggle + Copy Link buttons */}
            {requirePin ? (
              <div className="inline-flex h-7 items-center overflow-hidden rounded-md border border-line-strong bg-canvas">
                <button
                  type="button"
                  onClick={() => onCopy('pin', hostRoom.pin ?? '')}
                  title="Copy 6-digit meeting code"
                  className="inline-flex h-full items-center gap-1.5 whitespace-nowrap px-2.5 font-mono text-[11px] font-semibold tracking-wide text-ink transition hover:bg-surface"
                >
                  <span className="text-[10px] font-medium uppercase text-ink-3">Code</span>
                  <span>{copiedKey === 'pin' ? 'Copied' : formattedPin}</span>
                  {copiedKey === 'pin' ? (
                    <Check className="h-3 w-3 text-live-text" />
                  ) : (
                    <Copy className="h-3 w-3 text-ink-3" />
                  )}
                </button>
                <button
                  type="button"
                  disabled={togglingPin}
                  onClick={onToggleRequirePin}
                  aria-label="Join code required — click to disable code requirement"
                  title="Join code required — click to allow joining via link without code"
                  className="inline-flex h-full items-center border-l border-line px-1.5 text-ink-2 transition hover:bg-surface hover:text-ink disabled:opacity-50"
                >
                  <Lock className="h-3 w-3 text-live-text" />
                </button>
              </div>
            ) : (
              <button
                type="button"
                disabled={togglingPin}
                onClick={onToggleRequirePin}
                title="Join code disabled — click to require a 6-digit code"
                className="inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-surface px-2.5 text-[11px] font-medium text-ink-2 transition hover:border-accent hover:text-ink disabled:opacity-50"
              >
                <LockOpen className="h-3 w-3 text-warn-text" />
                <span>No Code</span>
              </button>
            )}

            <button
              type="button"
              onClick={() => onCopy('link', shareUrl)}
              title={
                isPublicFunnelRoom
                  ? 'Copy public meeting invite link (works for anyone & other Tailscale accounts)'
                  : 'Copy meeting invite link (your Tailscale account only until Public Link is enabled)'
              }
              className="ta-control-shadow inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line-strong bg-surface px-2.5 text-[11.5px] font-medium text-ink transition hover:border-accent hover:bg-surface-hover"
            >
              {copiedKey === 'link' ? (
                <Check className="h-3 w-3 text-live-text" />
              ) : isPublicFunnelRoom ? (
                <Globe className="h-3.5 w-3.5 text-live-text" />
              ) : (
                <Link2 className="h-3.5 w-3.5 text-accent-text" />
              )}
              <span>
                {copiedKey === 'link'
                  ? 'Copied Link'
                  : isPublicFunnelRoom
                    ? 'Copy Public Link'
                    : 'Copy Link'}
              </span>
            </button>

            {canEnablePublicFunnel && (
              <button
                type="button"
                disabled={enablingFunnel}
                onClick={onEnablePublicFunnel}
                title="Enable Public Tailscale Funnel (:8443) so users on other Tailscale accounts or browsers can join"
                className="inline-flex h-7 items-center gap-1 whitespace-nowrap rounded-md border border-accent-border bg-accent-soft px-2 text-[11px] font-medium text-accent-text transition hover:bg-accent/20 disabled:opacity-50"
              >
                <Globe className="h-3 w-3" />
                <span>{enablingFunnel ? 'Enabling…' : 'Make Public'}</span>
              </button>
            )}

            {shareIpUrl && (
              <button
                type="button"
                title="Copy direct Tailscale IP link (DNS bypass)"
                onClick={() => onCopy('ip-link', shareIpUrl)}
                className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2 text-[11.5px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
              >
                {copiedKey === 'ip-link' ? (
                  <Check className="h-3 w-3 text-live-text" />
                ) : (
                  <Copy className="h-3 w-3 text-ink-3" />
                )}
                {copiedKey === 'ip-link' ? 'Copied IP' : 'IP'}
              </button>
            )}

            <button
              type="button"
              aria-label="Show QR code"
              title="Scan QR code to join from phone, iPad, or Mac"
              onClick={onOpenQr}
              className="ta-control-shadow inline-flex h-7 items-center gap-1 rounded-md border border-line-strong bg-surface px-2 text-[11.5px] font-medium text-ink-2 transition hover:bg-surface-hover hover:text-ink"
            >
              <QrCode className="h-3.5 w-3.5 text-ink-3" />
              QR
            </button>
          </>
        )}

        {/* Sharer's quick Allow/Stop Remote Control action (works for Host A AND Member B!) */}
        {isMeSharing && otherMembers.length > 0 && myCanBeControlled && !anyControlGranted && (
          <button
            type="button"
            title="Allow a room member to control your mouse & keyboard"
            onClick={onAllowControlQuick}
            className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-[11.5px] font-semibold text-accent-ink transition hover:bg-accent-hover"
          >
            <MousePointer2 className="h-3.5 w-3.5" />
            Allow Control
          </button>
        )}

        {isMeSharing && anyControlGranted && (
          <button
            type="button"
            title="Revoke all remote control on your computer immediately (Ctrl+Alt+Shift+Backspace)"
            onClick={onPanicCut}
            className="inline-flex h-7 items-center gap-1.5 rounded-md bg-danger px-2.5 text-[11.5px] font-semibold text-white transition hover:brightness-110"
          >
            <OctagonAlert className="h-3.5 w-3.5" />
            Stop Control
          </button>
        )}

        {/* Viewer's Control status + Request Control action (works for Host A viewing B AND Member B viewing A!) */}
        {isSomeoneElseSharing && (
          <>
            <span
              className={`inline-flex h-7 items-center gap-1.5 rounded-md border px-2.5 text-[11.5px] font-medium ${
                canControl
                  ? 'border-warn/40 bg-warn-soft text-warn-text'
                  : 'border-line-strong bg-surface text-ink-2'
              }`}
            >
              {canControl ? (
                <>
                  <MousePointer2 className="h-3 w-3" />
                  Controlling {activeSharerName}
                </>
              ) : (
                <>
                  <ShieldCheck className="h-3 w-3 text-live-text" />
                  {t('session.viewOnly')}
                </>
              )}
            </span>

            {activeRtcConnected && !canControl && activeSharerCanControl && (
              <button
                type="button"
                disabled={controlReqSent}
                onClick={onRequestControl}
                className="ta-primary-shadow inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-[11.5px] font-medium text-accent-ink transition hover:bg-accent-hover disabled:opacity-60"
              >
                <MousePointer2 className="h-3 w-3" />
                {controlReqSent ? 'Control Requested…' : 'Request Control'}
              </button>
            )}

            <button
              type="button"
              aria-pressed={hudVisible}
              aria-label={hudVisible ? t('hud.hide') : t('hud.show')}
              title={hudVisible ? t('hud.hide') : t('hud.show')}
              onClick={onToggleHud}
              className={`inline-flex h-7 w-7 items-center justify-center rounded-md border transition ${
                hudVisible
                  ? 'border-accent-border bg-accent-soft text-accent-text'
                  : 'border-line-strong bg-surface text-ink-2 hover:bg-surface-hover hover:text-ink'
              }`}
            >
              <Activity className="h-3.5 w-3.5" />
            </button>
          </>
        )}

        {/* Subtle Privacy Screen Active Status Pill */}
        {privacyScreenSupported && privacyScreenEnabled && (
          <button
            type="button"
            disabled={privacyScreenBusy}
            onClick={onTogglePrivacyScreen}
            title={
              privacyScreenHint
                ? `${t('session.privacyScreenDisable')} — ${privacyScreenHint}`
                : t('session.privacyScreenDisable')
            }
            className="inline-flex h-7 items-center gap-1.5 rounded-md border border-warn/40 bg-warn-soft px-2.5 text-[11px] font-medium text-warn-text transition hover:bg-warn/20 disabled:opacity-50"
          >
            <EyeOff className="h-3 w-3" />
            <span>{t('session.privacyScreenOn')}</span>
          </button>
        )}

        <LanguageSwitcher />
        <ThemeSwitcher compact />

        {/* Quick Inspector Toggle & Compact Unread Indicators */}
        <div className="flex items-center gap-0.5 border-l border-line pl-1.5">
          {!drawer &&
            inspectorTabs.map((tab) => {
              const Icon = tab.icon;
              return (
                <button
                  key={tab.id}
                  type="button"
                  aria-label={tab.label}
                  title={tab.label}
                  onClick={() => onOpenDrawerTab(tab.id)}
                  className="relative inline-flex h-7 w-7 items-center justify-center rounded-md text-ink-2 transition hover:bg-surface hover:text-ink"
                >
                  <Icon className="h-3.5 w-3.5" />
                  {tab.badge && (
                    <span className="absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-warn" />
                  )}
                </button>
              );
            })}

          <button
            type="button"
            aria-label={t('shortcuts.title')}
            title={`${t('shortcuts.title')} (?)`}
            onClick={onToggleShortcuts}
            className={`inline-flex h-7 w-7 items-center justify-center rounded-md transition ${
              shortcutsOpen
                ? 'bg-surface-active text-ink'
                : 'text-ink-2 hover:bg-surface hover:text-ink'
            }`}
          >
            <Keyboard className="h-3.5 w-3.5" />
          </button>

          <button
            type="button"
            aria-label={drawer ? 'Hide inspector' : 'Show inspector'}
            title={drawer ? 'Hide inspector' : 'Show inspector'}
            onClick={onToggleInspector}
            className={`inline-flex h-7 w-7 items-center justify-center rounded-md transition ${
              drawer ? 'bg-surface-active text-ink' : 'text-ink-2 hover:bg-surface hover:text-ink'
            }`}
          >
            <PanelRight className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>
    </header>
  );
}
