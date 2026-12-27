import type { AuditLogEntry, HealthResponse, PeerTrustEntry } from '@tailconnect/protocol';
import { Lock, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { useState } from 'react';
import { ActionError } from '../../components/ui/ActionError';
import { Button } from '../../components/ui/Button';
import { Segmented } from '../../components/ui/Segmented';
import { fieldClass, SettingRow, SettingsGroup } from '../../components/ui/SettingRow';
import { Switch } from '../../components/ui/Switch';
import { useSettingsData } from '../../components/ui/useSettingsData';
import { api } from '../../lib/api';
import { useHostI18n } from '../../lib/i18n';

async function readPeers() {
  return (await api.listTrustedPeers()).peers ?? [];
}

export function PeopleAndPrivacy({
  active,
  health,
  auditLogs,
}: {
  active: boolean;
  health: HealthResponse | null;
  auditLogs: AuditLogEntry[];
}) {
  const { t, locale } = useHostI18n();
  const {
    value: storedPeers = [],
    setValue: setStoredPeers,
    refresh: loadTrustedPeers,
    loading,
    failed,
    error: loadError,
  } = useSettingsData(readPeers);
  const [peerBusyId, setPeerBusyId] = useState<string | null>(null);
  const [newPeerLogin, setNewPeerLogin] = useState('');
  const [newPeerName, setNewPeerName] = useState('');
  const [error, setError] = useState<unknown>(null);
  const handleAddTrustedPeer = async (e: React.FormEvent) => {
    e.preventDefault();
    const login = newPeerLogin.trim();
    if (!login || peerBusyId === '__new') return;
    setPeerBusyId('__new');
    setError(null);
    try {
      await api.upsertTrustedPeer({
        tailnet_login: login,
        display_name: newPeerName.trim() || login,
        trusted: true,
        allow_input_default: false,
      });
      setNewPeerLogin('');
      setNewPeerName('');
      await loadTrustedPeers();
    } catch (err) {
      setError(err ?? true);
    } finally {
      setPeerBusyId(null);
    }
  };

  const handlePatchPeerTrust = async (
    peer: PeerTrustEntry,
    patch: { trusted?: boolean; allow_input_default?: boolean },
  ) => {
    setPeerBusyId(peer.id);
    setError(null);
    try {
      const updated = await api.updatePeerTrust(peer.id, patch);
      setStoredPeers((prev) => prev?.map((p) => (p.id === peer.id ? updated : p)));
    } catch (err) {
      setError(err ?? true);
    } finally {
      setPeerBusyId(null);
    }
  };

  const handleDeleteTrustedPeer = async (peerId: string) => {
    setPeerBusyId(peerId);
    setError(null);
    try {
      await api.deleteTrustedPeer(peerId);
      setStoredPeers((prev) => prev?.filter((p) => p.id !== peerId));
    } catch (err) {
      setError(err ?? true);
    } finally {
      setPeerBusyId(null);
    }
  };

  return (
    <>
      {active && (
        <>
          <SettingsGroup
            title={t('settings.trusted')}
            action={
              <span className="text-ink-2 tabular-nums">
                {t('settings.trustedCount', { count: storedPeers.filter((p) => p.trusted).length })}
              </span>
            }
          >
            <p className="max-w-[72ch] leading-relaxed text-ink-2">{t('settings.trustHint')}</p>
            <form
              className="flex flex-col items-start gap-2 @lg:flex-row @lg:flex-wrap @lg:items-end"
              onSubmit={handleAddTrustedPeer}
            >
              <label className="w-full space-y-1.5 text-sm font-medium @lg:min-w-44 @lg:flex-1">
                <span>{t('settings.login')}</span>
                <input
                  type="text"
                  autoCapitalize="none"
                  className={`${fieldClass} block w-full`}
                  value={newPeerLogin}
                  onChange={(e) => setNewPeerLogin(e.target.value)}
                />
              </label>
              <label className="w-full space-y-1.5 text-sm font-medium @lg:min-w-40 @lg:flex-1">
                <span>{t('settings.label')}</span>
                <input
                  type="text"
                  className={`${fieldClass} block w-full`}
                  value={newPeerName}
                  onChange={(e) => setNewPeerName(e.target.value)}
                />
              </label>
              <Button
                type="submit"
                variant="primary"
                icon={<Plus aria-hidden size={16} />}
                disabled={!newPeerLogin.trim() || peerBusyId === '__new'}
              >
                {peerBusyId === '__new' ? t('common.loading') : t('settings.add')}
              </Button>
            </form>
            {error !== null && <ActionError message={t('settings.changeError')} detail={error} />}
            {failed && (
              <ActionError
                message={t('settings.loadError')}
                detail={loadError}
                retry={loadTrustedPeers}
              />
            )}
            {loading ? (
              <p role="status">{t('common.loading')}</p>
            ) : (
              !storedPeers.length &&
              !failed && <p className="text-ink-2">{t('settings.noPeople')}</p>
            )}
            {storedPeers.map((peer) => {
              const hasLogin = Boolean(peer.tailnet_login?.trim());
              const busy = peerBusyId === peer.id;
              return (
                <SettingRow
                  key={peer.id}
                  title={<span data-selectable>{peer.display_name}</span>}
                  description={
                    <span data-selectable>
                      {hasLogin ? peer.tailnet_login : t('settings.anonymous')}
                    </span>
                  }
                  stacked
                >
                  <div className="flex flex-wrap items-center gap-x-5 gap-y-1">
                    <span className="inline-flex items-center gap-2">
                      {t('settings.approve')}
                      <Switch
                        label={t('settings.forPerson', {
                          action: t('settings.approve'),
                          name: peer.display_name,
                        })}
                        busy={busy}
                        disabled={!hasLogin}
                        checked={peer.trusted}
                        onChange={(trusted) => handlePatchPeerTrust(peer, { trusted })}
                      />
                    </span>
                    <span className="inline-flex items-center gap-2">
                      {t('settings.control')}
                      <Switch
                        label={t('settings.forPerson', {
                          action: t('settings.control'),
                          name: peer.display_name,
                        })}
                        busy={busy}
                        disabled={!peer.trusted || !hasLogin}
                        checked={peer.allow_input_default}
                        onChange={(allow_input_default) =>
                          handlePatchPeerTrust(peer, { allow_input_default })
                        }
                      />
                    </span>
                    <Button
                      variant="ghost"
                      className="text-danger-text! @lg:ml-auto"
                      disabled={busy}
                      icon={<Trash2 size={16} aria-hidden />}
                      aria-label={t('settings.forPerson', {
                        action: t('settings.remove'),
                        name: peer.display_name,
                      })}
                      onClick={() => handleDeleteTrustedPeer(peer.id)}
                    >
                      {t('settings.remove')}
                    </Button>
                  </div>
                </SettingRow>
              );
            })}
          </SettingsGroup>
          <SettingsGroup
            title={t('settings.activity')}
            action={
              <span className="text-ink-2 tabular-nums">
                {t('settings.events', { count: auditLogs.length })}
              </span>
            }
          >
            {auditLogs.length === 0 ? (
              <p className="text-ink-2">{t('settings.noEvents')}</p>
            ) : (
              <ul className="max-h-60 divide-y divide-line overflow-y-auto pr-2">
                {auditLogs.map((entry) => (
                  <li
                    key={entry.id}
                    data-selectable
                    className="flex flex-wrap items-center justify-between gap-2 py-2.5 tabular-nums"
                  >
                    <span className="font-medium">{entry.action}</span>
                    <span className="text-ink-2">{entry.actor_id}</span>
                    <time className="text-[13px] text-ink-2" dateTime={entry.created_at}>
                      {new Date(entry.created_at).toLocaleString(locale)}
                    </time>
                  </li>
                ))}
              </ul>
            )}
          </SettingsGroup>
        </>
      )}
      <Statistics active={active} dev={health?.mode === 'dev-local'} />
    </>
  );
}

function Statistics({ active, dev }: { active: boolean; dev: boolean }) {
  const { t } = useHostI18n();
  const {
    value: status,
    setValue: setStatus,
    refresh: loadSettings,
    loading,
    failed,
    error: loadError,
  } = useSettingsData(api.getTelemetrySettings);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [payloadTab, setPayloadTab] = useState<'heartbeat' | 'session_end' | 'crash'>('heartbeat');
  const handleToggle = async () => {
    if (!status || status.locked_by_env || saving) return;
    setSaving(true);
    setError(null);
    try {
      const updated = await api.updateTelemetrySettings({ enabled: !status.enabled });
      setStatus(updated);
    } catch (err) {
      setError(err ?? true);
    } finally {
      setSaving(false);
    }
  };

  if (!active) return null;
  const activePayload =
    payloadTab === 'heartbeat'
      ? status?.sample_heartbeat
      : payloadTab === 'crash'
        ? status?.sample_crash
        : status?.sample_session_end;

  return (
    <SettingsGroup
      title={t('settings.statistics')}
      action={
        <Button
          icon={
            <RefreshCw
              size={16}
              aria-hidden
              className={loading ? 'motion-safe:animate-spin' : ''}
            />
          }
          disabled={loading}
          onClick={() => {
            setError(null);
            void loadSettings();
          }}
        >
          {t('host.refresh')}
        </Button>
      }
    >
      {failed && (
        <ActionError message={t('settings.loadError')} detail={loadError} retry={loadSettings} />
      )}
      {error !== null && <ActionError message={t('settings.changeError')} detail={error} />}
      <SettingRow title={t('settings.share')} description={t('settings.shareHint')}>
        <Switch
          label={t('settings.share')}
          checked={status?.enabled ?? false}
          busy={saving || loading}
          disabled={!status || status.locked_by_env}
          onChange={handleToggle}
        />
      </SettingRow>
      {status?.locked_by_env && (
        <p data-selectable className="flex items-start gap-2 text-warn-text">
          <Lock className="mt-0.5 shrink-0" size={16} aria-hidden />
          {t('settings.locked', { reason: status.lock_reason || t('settings.unknown') })}
        </p>
      )}
      {status && (
        <details>
          <summary className="w-fit cursor-pointer py-3 font-semibold text-accent-text">
            {t('settings.preview')}
          </summary>
          <div className="space-y-4">
            {dev && (
              <p data-selectable className="text-ink-2">
                {t('settings.dev')}
              </p>
            )}
            <dl className="space-y-2">
              {[
                [
                  t('settings.collector'),
                  [status.backend, status.endpoint].filter(Boolean).join(' · '),
                ],
                [
                  t('settings.hash'),
                  [status.install_hash_preview, status.current_month].filter(Boolean).join(' · '),
                ],
                [t('settings.lastReport'), status.last_heartbeat_day || t('settings.never')],
                [t('settings.file'), t('settings.owner')],
              ].map(([label, value]) => (
                <div key={label} className="flex flex-wrap justify-between gap-x-4">
                  <dt className="text-ink-2">{label}</dt>
                  <dd data-selectable className="tabular-nums">
                    {value || t('settings.unknown')}
                  </dd>
                </div>
              ))}
            </dl>
            <Segmented
              label={t('settings.preview')}
              value={payloadTab}
              onChange={setPayloadTab}
              options={[
                { id: 'heartbeat', label: t('settings.daily') },
                { id: 'session_end', label: t('settings.sessionEnd') },
                { id: 'crash', label: t('settings.crashReport') },
              ]}
            />
            <pre
              data-selectable
              className="whitespace-pre-wrap break-all font-mono text-[13px] tabular-nums"
            >
              {activePayload ? JSON.stringify(activePayload, null, 2) : t('settings.unknown')}
            </pre>
            <ul data-selectable className="list-disc space-y-2 pl-5 text-ink-2">
              {['excluded', 'monthly', 'throttle', 'crashes', 'optOut', 'timeout'].map((key) => (
                <li key={key}>{t(`settings.${key}`)}</li>
              ))}
            </ul>
          </div>
        </details>
      )}
    </SettingsGroup>
  );
}
