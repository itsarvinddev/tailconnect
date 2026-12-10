import { Monitor, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import {
  type DisplayManagerStatus,
  type DisplayMode,
  displayManager,
  formatManagedMode,
  matchingDisplayMode,
  viewerDisplayMode,
} from '../../lib/displayManager';

/** Host-only controls; API enforces host identity for every display change. */
export function DisplayManagerPanel() {
  const [status, setStatus] = useState<DisplayManagerStatus | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState('');
  const [width, setWidth] = useState(1920);
  const [height, setHeight] = useState(1080);
  const [scale, setScale] = useState(1);
  const [refreshHz, setRefreshHz] = useState(60);
  const refresh = useCallback(async () => {
    try {
      setStatus(await displayManager.status());
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Display query failed');
    }
  }, []);
  useEffect(() => {
    void refresh();
  }, [refresh]);

  const perform = async (action: () => Promise<unknown>, message: string) => {
    if (busy) return;
    setBusy(true);
    setNotice('');
    try {
      await action();
      await refresh();
      setNotice(message);
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Display change failed');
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
          Display management
        </span>
        <button
          type="button"
          disabled={busy}
          onClick={() => void refresh()}
          className="text-ink-3 hover:text-ink disabled:opacity-50"
          aria-label="Refresh display modes"
        >
          <RefreshCw className="h-3.5 w-3.5" />
        </button>
      </div>
      {status?.hint && <p className="text-[11px] text-ink-3">{status.hint}</p>}
      {status?.displays.map((d) => {
        const matched = matchingDisplayMode(d.modes, viewer.width, viewer.height, viewer.scale);
        return (
          <div key={d.id} className="space-y-2 rounded-md border border-line p-3">
            <div className="flex items-center justify-between gap-2 text-xs">
              <span className="truncate text-ink">{d.name}</span>
              {d.virtual && (
                <button
                  type="button"
                  disabled={busy}
                  aria-label={`Remove ${d.name}`}
                  className="text-danger-text disabled:opacity-50"
                  onClick={() =>
                    void perform(() => displayManager.remove(d.id), 'Virtual display removed')
                  }
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
            <p className="font-mono text-[10px] text-ink-3">{formatManagedMode(d.current)}</p>
            {status.can_set_mode && (
              <>
                <select
                  disabled={busy}
                  aria-label={`Mode for ${d.name}`}
                  className="h-7 w-full rounded border border-line bg-inset px-2 text-[11px] text-ink"
                  value={JSON.stringify(d.current)}
                  onChange={(e) => {
                    const next = JSON.parse(e.target.value) as DisplayMode;
                    void perform(() => displayManager.setMode(d.id, next), 'Display mode applied');
                  }}
                >
                  {!d.modes.some((m) => JSON.stringify(m) === JSON.stringify(d.current)) && (
                    <option value={JSON.stringify(d.current)}>
                      {formatManagedMode(d.current)}
                    </option>
                  )}
                  {d.modes.map((m) => (
                    <option key={JSON.stringify(m)} value={JSON.stringify(m)}>
                      {formatManagedMode(m)}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={busy || !matched}
                  title={
                    matched
                      ? formatManagedMode(matched)
                      : 'This display does not advertise a mode matching your screen.'
                  }
                  className="text-[11px] text-accent-text disabled:text-ink-3 disabled:opacity-60"
                  onClick={() => {
                    if (matched)
                      void perform(
                        () => displayManager.setMode(d.id, matched),
                        'Display now matches your screen',
                      );
                  }}
                >
                  Match my screen ({viewer.width} × {viewer.height}, {viewer.scale}×)
                </button>
              </>
            )}
          </div>
        );
      })}
      {status?.can_create && (
        <div className="space-y-2 border-t border-line pt-3">
          <p className="text-[11px] text-ink-2">Create a virtual display</p>
          <div className="grid grid-cols-2 gap-2">
            <label className="text-[10px] text-ink-3">
              Width
              <input
                type="number"
                min={320}
                max={4096}
                value={width}
                disabled={busy}
                onChange={(e) => setWidth(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              />
            </label>
            <label className="text-[10px] text-ink-3">
              Height
              <input
                type="number"
                min={200}
                max={4096}
                value={height}
                disabled={busy}
                onChange={(e) => setHeight(Number(e.target.value))}
                className="mt-1 h-7 w-full rounded border border-line bg-inset px-2 text-xs text-ink"
              />
            </label>
            <label className="text-[10px] text-ink-3">
              Scale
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
              Refresh rate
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
              void perform(() => displayManager.create(mode), 'Virtual display created')
            }
            className="flex items-center gap-1 text-[11px] text-accent-text disabled:opacity-50"
          >
            <Plus className="h-3 w-3" />
            Create display
          </button>
          <button
            type="button"
            disabled={busy}
            className="text-[11px] text-accent-text disabled:opacity-50"
            onClick={() =>
              void perform(
                () => displayManager.create(viewer),
                'Virtual display created to match your screen',
              )
            }
          >
            Create to match my screen
          </button>
        </div>
      )}
      {notice && (
        <p role="status" className="text-[11px] text-ink-2">
          {notice}
        </p>
      )}
    </div>
  );
}
