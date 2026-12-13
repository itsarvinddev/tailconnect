import { Monitor, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../lib/api';
import {
  type DisplayManagerStatus,
  type DisplayMode,
  displayManager,
  displayModeKey,
  formatManagedMode,
  matchingDisplayMode,
  viewerDisplayMode,
} from '../../lib/displayManager';
import { useHostI18n } from '../../lib/i18n';

/** Host-only controls; API enforces host identity for every display change. */
export function DisplayManagerPanel() {
  const { t } = useHostI18n();
  const [status, setStatus] = useState<DisplayManagerStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState('');
  const [width, setWidth] = useState(1920);
  const [height, setHeight] = useState(1080);
  const [scale, setScale] = useState(1);
  const [refreshHz, setRefreshHz] = useState(60);
  const [approved, setApproved] = useState<'prepare' | 'recover' | null>(null);
  const action = status?.can_recover ? 'recover' : status?.can_prepare ? 'prepare' : null;
  const [approveDriver, setApproveDriver] = useState(false);
  const refresh = useCallback(async (): Promise<boolean> => {
    try {
      setApproved(null);
      setNotice('');
      setStatus(await displayManager.status());
      return true;
    } catch (err) {
      setStatus(null);
      setNotice(err instanceof Error ? err.message : t('host.displayQueryFailed'));
      return false;
    }
  }, [t]);
  useEffect(() => {
    void refresh();
  }, [refresh]);

  const perform = async (action: () => Promise<unknown>, message: string) => {
    if (busy) return;
    setBusy(true);
    setNotice('');
    try {
      await action();
      const refreshed = await refresh();
      if (refreshed) {
        setNotice(message);
      }
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('host.displayChangeFailed'));
    } finally {
      setBusy(false);
    }
  };

  const createForSharing = async () => {
    if (busy || !action || approved !== action) return;
    setApproved(null);
    setBusy(true);
    setNotice('');
    try {
      const created = await displayManager[action]();
      const [refreshed, capture] = await Promise.all([
        refresh(),
        api.getCaptureStatus().catch(() => null),
      ]);
      if (!refreshed) return;
      const id = created.capture_id;
      const verified =
        created.virtual &&
        id &&
        capture?.capture_ready &&
        capture.active_display_id === id &&
        capture.displays.some((d) => d.id === id);
      setNotice(
        verified ? t('host.displayRecovered', { name: created.name }) : t('host.displayUnverified'),
      );
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('host.displayChangeFailed'));
    } finally {
      setBusy(false);
    }
  };
  const mode: DisplayMode = { width, height, scale, refresh_hz: refreshHz };
  const viewer = viewerDisplayMode(
    window.screen.width,
    window.screen.height,
    window.devicePixelRatio,
  );
  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between">
        <span className="flex items-center gap-2 text-xs font-semibold text-ink">
          <Monitor className="h-4 w-4" />
          {t('host.displayManagement')}
        </span>
        <button
          type="button"
          disabled={busy}
          onClick={() => void refresh()}
          className="text-ink-3 hover:text-ink disabled:opacity-50"
          aria-label={t('host.refreshDisplays')}
        >
          <RefreshCw className="h-3.5 w-3.5" />
        </button>
      </div>
      {status?.hint && <p className="text-[11px] text-ink-3">{status.hint}</p>}
      {status?.capture_hint && <p className="text-[11px] text-warn-text">{status.capture_hint}</p>}
      {notice && (
        <p role="status" className="text-[11px] text-ink-2">
          {notice}
        </p>
      )}
      {action && (
        <div className="space-y-2 rounded border border-line p-3">
          {action === 'prepare' && (
            <p className="text-[11px] text-ink-2">{t('host.closedLidHint')}</p>
          )}
          <label className="flex items-start gap-2 text-[11px] text-ink-2">
            <input
              type="checkbox"
              checked={approved === action}
              disabled={busy}
              onChange={(e) => setApproved(e.target.checked ? action : null)}
            />
            {t('host.displayRecoveryConsent')}
          </label>
          <button
            type="button"
            disabled={busy || approved !== action}
            className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
            onClick={() => void createForSharing()}
          >
            {t(action === 'prepare' ? 'host.prepareDisplay' : 'host.createVirtualDisplay')}
          </button>
        </div>
      )}
      {status?.can_install_driver && (
        <div className="space-y-2 rounded border border-line p-3">
          <label className="flex items-start gap-2 text-[11px] text-ink-2">
            <input
              type="checkbox"
              checked={approveDriver}
              disabled={busy}
              onChange={(e) => setApproveDriver(e.target.checked)}
            />
            {t('host.driverConsent')}
          </label>
          <button
            type="button"
            disabled={busy || !approveDriver}
            className="rounded border border-line-strong px-3 py-1.5 text-xs disabled:opacity-50"
            onClick={() =>
              void perform(async () => {
                await displayManager.installDriver();
                setApproveDriver(false);
              }, t('host.ready'))
            }
          >
            {t('host.installDriver')}
          </button>
        </div>
      )}
      {status?.displays?.map((d) => {
        const matched = matchingDisplayMode(d.modes, viewer.width, viewer.height, viewer.scale);
        const seenModeKeys = new Set<string>();
        const uniqueModes = d.modes.filter((m) => {
          const key = displayModeKey(m);
          if (seenModeKeys.has(key)) return false;
          seenModeKeys.add(key);
          return true;
        });
        return (
          <div key={d.id} className="space-y-2 rounded-md border border-line p-3">
            <div className="flex items-center justify-between gap-2 text-xs">
              <span className="truncate text-ink">{d.name}</span>
              {d.virtual && (
                <button
                  type="button"
                  disabled={busy}
                  aria-label={t('host.removeDisplay', { name: d.name })}
                  className="text-danger-text disabled:opacity-50"
                  onClick={() =>
                    void perform(() => displayManager.remove(d.id), t('host.displayRemoved'))
                  }
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <p className="font-mono text-[10px] text-ink-3">{formatManagedMode(d.current)}</p>
            {d.state === 'active_when_shared' && (
              <p className="text-[11px] text-ink-3">{t('host.displayStartsWhenShared')}</p>
            )}
            {status.can_set_mode && (
              <>
                <select
                  disabled={busy}
                  aria-label={t('host.displayModeFor', { name: d.name })}
                  className="h-7 w-full rounded border border-line bg-inset px-2 text-[11px] text-ink"
                  value={displayModeKey(d.current)}
                  onChange={(e) => {
                    const next = uniqueModes.find((m) => displayModeKey(m) === e.target.value);
                    if (next)
                      void perform(
                        () => displayManager.setMode(d.id, next),
                        t('host.displayModeApplied'),
                      );
                  }}
                >
                  {!uniqueModes.some((m) => displayModeKey(m) === displayModeKey(d.current)) && (
                    <option value={displayModeKey(d.current)}>
                      {formatManagedMode(d.current)}
                    </option>
                  )}
                  {uniqueModes.map((m) => (
                    <option key={displayModeKey(m)} value={displayModeKey(m)}>
                      {formatManagedMode(m)}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={busy || !matched}
                  title={matched ? formatManagedMode(matched) : t('host.noMatchingMode')}
                  className="text-[11px] text-accent-text disabled:text-ink-3 disabled:opacity-60"
                  onClick={() => {
                    if (matched)
                      void perform(
                        () => displayManager.setMode(d.id, matched),
                        t('host.displayMatched'),
                      );
                  }}
                >
                  {t('host.matchMyScreen', {
                    width: viewer.width,
                    height: viewer.height,
                    scale: viewer.scale,
                  })}
                </button>
              </>
            )}
          </div>
        );
      })}
      {status?.can_create && !status.can_recover && (
        <div className="space-y-2 border-t border-line pt-3">
          <p className="text-[11px] text-ink-2">{t('host.createVirtualDisplay')}</p>
          <div className="grid grid-cols-2 gap-2">
            <label className="text-[10px] text-ink-3">
              {t('host.width')}
              <input
                type="number"
                min={320}
                max={8192 / scale}
                value={width}
                disabled={busy}
                onChange={(e) => setWidth(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              />
            </label>
            <label className="text-[10px] text-ink-3">
              {t('host.height')}
              <input
                type="number"
                min={200}
                max={8192 / scale}
                value={height}
                disabled={busy}
                onChange={(e) => setHeight(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              />
            </label>
            <label className="text-[10px] text-ink-3">
              {t('host.scale')}
              <select
                value={scale}
                disabled={busy}
                onChange={(e) => setScale(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              >
                <option value={1}>1×</option>
                <option value={2}>2× HiDPI</option>
              </select>
            </label>
            <label className="text-[10px] text-ink-3">
              {t('host.refreshRate')}
              <select
                value={refreshHz}
                disabled={busy}
                onChange={(e) => setRefreshHz(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              >
                <option value={30}>30 Hz</option>
                <option value={60}>60 Hz</option>
                <option value={120}>120 Hz</option>
              </select>
            </label>
          </div>
          <button
            type="button"
            disabled={busy}
            onClick={() =>
              void perform(() => displayManager.create(mode), t('host.displayCreated'))
            }
            className="flex items-center gap-1 text-[11px] text-accent-text disabled:opacity-50"
          >
            <Plus className="h-3 w-3" />
            {t('host.createDisplay')}
          </button>
          <button
            type="button"
            disabled={busy}
            className="text-[11px] text-accent-text disabled:opacity-50"
            onClick={() =>
              void perform(() => displayManager.create(viewer), t('host.displayCreatedMatched'))
            }
          >
            {t('host.createDisplayMatched')}
          </button>
        </div>
      )}
    </div>
  );
}
