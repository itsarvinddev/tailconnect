import type { CaptureStatusResponse } from '@tailassist/protocol';
import { Monitor, Play, RefreshCw, Square, Volume2, VolumeX } from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { api } from '../../lib/api';
import {
  computeMonitorLayout,
  formatDisplaySummary,
  nextDisplaySelection,
} from '../../lib/displays';

const FPS_OPTIONS = [15, 30, 60];
const CODEC_OPTIONS: Array<{ value: 'auto' | 'h264' | 'vp8'; label: string }> = [
  { value: 'auto', label: 'Auto' },
  { value: 'h264', label: 'H.264' },
  { value: 'vp8', label: 'VP8' },
];

/**
 * Host-side control for the native capture pipeline (Wayland ScreenCast Portal
 * + PipeWire, X11, macOS AVFoundation, Windows DXGI/GDI) with proportional
 * multi-monitor selection and desktop audio loopback + echo exclusion controls.
 */
export function NativeCapturePanel() {
  const [{ status, displayId }, setCapture] = useState<{
    status: CaptureStatusResponse | null;
    displayId: string;
  }>({ status: null, displayId: 'display-0' });
  const [fps, setFps] = useState(30);
  const [codec, setCodec] = useState<'auto' | 'h264' | 'vp8'>('auto');
  const [audioEnabled, setAudioEnabled] = useState(true);
  const [excludeSelfAudio, setExcludeSelfAudio] = useState(true);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const next = await api.getCaptureStatus();
      setCapture((prev) => ({
        status: next,
        displayId: nextDisplaySelection(prev.displayId, prev.status?.active_display_id, next),
      }));
    } catch {
      // Transient failure; the next poll retries.
    }
  }, []);

  useEffect(() => {
    void refresh();
    const timer = window.setInterval(() => void refresh(), 3000);
    return () => window.clearInterval(timer);
  }, [refresh]);

  const startWith = useCallback(
    async (
      targetDisplayId: string,
      opts?: { resetPortalToken?: boolean; targetFps?: number; codec?: 'auto' | 'h264' | 'vp8' },
    ) => {
      if (busy) return;
      setBusy(true);
      setNotice(null);
      const nextFps = opts?.targetFps ?? fps;
      const nextCodec = opts?.codec ?? codec;
      try {
        const next = await api.startCapture({
          display_id: targetDisplayId,
          target_fps: nextFps,
          codec: nextCodec,
          audio_enabled: audioEnabled,
          exclude_self_audio: excludeSelfAudio,
          allow_test_pattern: status?.display_server === 'headless',
          reset_portal_token: opts?.resetPortalToken ?? false,
        });
        setCapture({ status: next, displayId: next.active_display_id ?? targetDisplayId });
        const picked = next.displays.find(
          (d) => d.id === (next.active_display_id ?? targetDisplayId),
        );
        setNotice(
          next.streaming
            ? `Streaming ${picked?.name ?? targetDisplayId} at ${nextFps} fps (${(next.active_codec ?? nextCodec).toUpperCase()})`
            : 'Native capture did not start',
        );
      } catch (err) {
        setNotice(err instanceof Error ? err.message : 'Capture start failed');
      } finally {
        setBusy(false);
      }
    },
    [audioEnabled, busy, codec, excludeSelfAudio, fps, status?.display_server],
  );

  const stop = useCallback(async () => {
    if (busy) return;
    setBusy(true);
    setNotice(null);
    try {
      const next = await api.stopCapture();
      setCapture((prev) => ({ ...prev, status: next }));
      setNotice('Native capture stopped');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Capture stop failed');
    } finally {
      setBusy(false);
    }
  }, [busy]);

  const streaming = status?.streaming ?? false;
  const recovering = status?.recovering ?? false;
  const canStop = streaming || recovering;
  const isWayland = status?.display_server === 'wayland';
  const displays = status?.displays ?? [];
  const selectedAvailable =
    !!displayId &&
    (status?.display_server !== 'quartz' || displays.some((d) => d.id === displayId));
  const layout = useMemo(() => computeMonitorLayout(displays), [displays]);

  const handleTileClick = (id: string) => {
    setCapture((prev) => ({ ...prev, displayId: id }));
    if (streaming && id !== status?.active_display_id) {
      void startWith(id, { resetPortalToken: isWayland });
    }
  };

  return (
    <div className="space-y-4">
      {/* Proportional Interactive Multi-Monitor Map */}
      <div className="space-y-2">
        <div className="flex items-center justify-between text-xs">
          <span className="font-semibold text-ink">
            Displays {displays.length > 0 ? `(${displays.length})` : ''}
          </span>
          <span className="text-[11px] text-ink-3">
            {streaming
              ? displays.length > 1
                ? 'Click display to switch'
                : 'Live capture'
              : recovering
                ? 'Waiting for the selected display'
                : 'Select target'}
          </span>
        </div>

        {layout.tiles.length > 0 ? (
          <div
            className="relative w-full overflow-hidden rounded-md border border-line bg-inset p-1.5"
            style={{ aspectRatio: `${layout.aspectRatio}`, minHeight: '92px', maxHeight: '164px' }}
          >
            <div className="relative h-full w-full">
              {layout.tiles.map((tile) => {
                const isSelected = tile.display.id === displayId;
                const isLive = streaming && tile.display.id === status?.active_display_id;
                return (
                  <button
                    key={tile.display.id}
                    type="button"
                    disabled={busy}
                    onClick={() => handleTileClick(tile.display.id)}
                    title={`${tile.display.name} (${formatDisplaySummary(tile.display)})`}
                    style={{
                      left: `${tile.leftPct}%`,
                      top: `${tile.topPct}%`,
                      width: `${tile.widthPct}%`,
                      height: `${tile.heightPct}%`,
                    }}
                    className="group absolute p-1 text-left focus:outline-none disabled:opacity-60"
                  >
                    <div
                      className={`flex h-full w-full flex-col justify-between rounded-[5px] border p-2 transition ${
                        isLive
                          ? 'border-live bg-live-soft'
                          : isSelected
                            ? 'border-accent bg-accent-soft'
                            : 'border-line-strong bg-surface hover:bg-surface-hover'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-1">
                        <span
                          className={`inline-flex h-4 min-w-4 items-center justify-center rounded px-1 font-mono text-[10px] font-semibold ${
                            isLive
                              ? 'bg-live text-black'
                              : isSelected
                                ? 'bg-accent text-accent-ink'
                                : 'bg-surface-active text-ink-2'
                          }`}
                        >
                          {tile.index + 1}
                        </span>
                        {isLive ? (
                          <span className="inline-flex items-center gap-1 font-mono text-[9.5px] font-semibold text-live-text">
                            <span className="h-1.5 w-1.5 rounded-full bg-live" />
                            LIVE
                          </span>
                        ) : tile.display.primary ? (
                          <span className="text-[9.5px] font-medium text-ink-3">Primary</span>
                        ) : null}
                      </div>
                      <div className="min-w-0">
                        <p className="truncate text-[11px] font-semibold text-ink">
                          {tile.display.name}
                        </p>
                        <p
                          className={`truncate font-mono text-[9.5px] ${
                            isSelected ? 'text-accent-text' : 'text-ink-3'
                          }`}
                        >
                          {formatDisplaySummary(tile.display)}
                        </p>
                      </div>
                    </div>
                  </button>
                );
              })}
            </div>
          </div>
        ) : (
          <div className="rounded-md border border-line bg-inset px-3 py-4 text-center text-[11px] text-ink-3">
            {status?.display_server === 'quartz'
              ? 'No shareable displays'
              : 'Detecting host displays...'}
          </div>
        )}
      </div>

      {status && !status.capture_ready && (
        <p className="rounded-md border border-line bg-warn-soft px-3 py-2 text-[11px] text-warn-text">
          {status.permissions_hint ?? 'Native capture is not available on this host.'}
        </p>
      )}

      {/* Frame Rate Segmented Control */}
      <div className="space-y-1.5">
        <span className="block text-[11.5px] text-ink-3">Frame Rate</span>
        <div className="grid grid-cols-3 gap-0.5 rounded-md border border-line bg-inset p-0.5">
          {FPS_OPTIONS.map((option) => (
            <button
              key={option}
              type="button"
              disabled={busy}
              onClick={() => {
                setFps(option);
                if (streaming) {
                  void startWith(displayId, { targetFps: option });
                }
              }}
              className={`h-6 rounded-[4px] font-mono text-[11px] font-medium transition ${
                fps === option ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
              }`}
            >
              {option} fps
            </button>
          ))}
        </div>
      </div>

      {/* Video Codec Segmented Control */}
      <div className="space-y-1.5">
        <div className="flex items-center justify-between text-[11.5px]">
          <span className="text-ink-3">Encoder</span>
          {status?.active_codec && (
            <span className="font-mono text-[10.5px] uppercase text-accent-text">
              {status.active_codec}
            </span>
          )}
        </div>
        <div className="grid grid-cols-3 gap-0.5 rounded-md border border-line bg-inset p-0.5">
          {CODEC_OPTIONS.map((option) => (
            <button
              key={option.value}
              type="button"
              disabled={busy}
              onClick={() => {
                setCodec(option.value);
                if (streaming) {
                  void startWith(displayId, { codec: option.value });
                }
              }}
              className={`h-6 rounded-[4px] font-mono text-[11px] font-medium transition ${
                codec === option.value ? 'bg-surface-active text-ink' : 'text-ink-2 hover:text-ink'
              }`}
            >
              {option.label}
            </button>
          ))}
        </div>
      </div>

      {/* Audio Loopback & Echo Exclusion Hairline Rows */}
      <div className="divide-y divide-line border-y border-line text-xs">
        <div className="flex items-center justify-between gap-2 py-2.5">
          <div className="flex items-center gap-2">
            {audioEnabled ? (
              <Volume2 className="h-3.5 w-3.5 text-ink-2" />
            ) : (
              <VolumeX className="h-3.5 w-3.5 text-ink-3" />
            )}
            <span className="text-ink-2">Desktop Audio</span>
          </div>
          <div className="flex items-center gap-2">
            <span
              className={`font-mono text-[10.5px] ${
                status?.audio_ready ? 'text-live-text' : 'text-warn-text'
              }`}
            >
              {status?.audio_ready ? 'ready' : 'unavailable'}
            </span>
            <button
              type="button"
              role="switch"
              aria-checked={audioEnabled}
              aria-label="Toggle desktop audio capture"
              onClick={() => setAudioEnabled((v) => !v)}
              className={`relative h-[18px] w-8 rounded-full border transition ${
                audioEnabled ? 'border-accent bg-accent' : 'border-line-strong bg-surface-active'
              }`}
            >
              <span
                className={`block h-3 w-3 rounded-full bg-white transition-transform ${
                  audioEnabled ? 'translate-x-3.5' : 'translate-x-0.5'
                }`}
              />
            </button>
          </div>
        </div>

        {audioEnabled && (
          <div className="flex items-center justify-between gap-2 py-2.5">
            <label htmlFor="echo-excl" className="cursor-pointer text-ink-2">
              Echo Exclusion
            </label>
            <input
              id="echo-excl"
              type="checkbox"
              checked={excludeSelfAudio}
              onChange={(e) => setExcludeSelfAudio(e.target.checked)}
              className="h-3.5 w-3.5 rounded border-line-strong bg-inset accent-accent"
            />
          </div>
        )}
      </div>

      {/* Primary Capture Action */}
      <div className="space-y-2">
        <button
          type="button"
          disabled={busy || (!canStop && (!status?.capture_ready || !selectedAvailable))}
          onClick={() => void (canStop ? stop() : startWith(displayId))}
          className={`flex h-8 w-full items-center justify-center gap-1.5 rounded-md px-3 text-xs font-medium transition disabled:opacity-50 ${
            canStop
              ? 'bg-danger-soft text-danger-text hover:bg-danger hover:text-white'
              : 'ta-primary-shadow bg-accent text-accent-ink hover:bg-accent-hover'
          }`}
        >
          {canStop ? (
            <>
              <Square className="h-3 w-3" />
              Stop Native Capture
            </>
          ) : (
            <>
              <Play className="h-3 w-3" />
              Start Native Capture
            </>
          )}
        </button>

        {streaming && isWayland && (
          <button
            type="button"
            disabled={busy}
            onClick={() => void startWith(displayId, { resetPortalToken: true })}
            className="ta-control-shadow flex h-7 w-full items-center justify-center gap-1.5 rounded-md border border-line-strong bg-surface px-3 text-xs font-medium text-ink transition hover:bg-surface-hover disabled:opacity-50"
          >
            <RefreshCw className="h-3 w-3" />
            Switch Wayland Source
          </button>
        )}
      </div>

      {/* Hairline Telemetry Specs */}
      <div className="divide-y divide-line border-t border-line text-[11.5px]">
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Video backend</span>
          <span className="font-mono text-ink">{status?.backend ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Display server</span>
          <span className="font-mono text-ink">{status?.display_server ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Audio backend</span>
          <span className="font-mono text-ink">{status?.audio_backend ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Audio exclusion</span>
          <span className="font-mono text-ink">{status?.audio_exclusion_mode ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Frames sent</span>
          <span className="font-mono text-ink">{(status?.frames_sent ?? 0).toLocaleString()}</span>
        </div>
        {status?.hardware_encoders && status.hardware_encoders.length > 0 && (
          <div className="flex items-center justify-between py-1.5">
            <span className="text-ink-3">HW encoders</span>
            <span className="font-mono text-ink">{status.hardware_encoders.join(', ')}</span>
          </div>
        )}
      </div>

      <p className="flex items-start gap-1.5 text-[11px] leading-relaxed text-ink-3">
        <Monitor className="mt-0.5 h-3 w-3 shrink-0" />
        <span>
          Captures the selected OS display natively. Rooms already publishing from the browser are
          skipped automatically.
        </span>
      </p>

      {notice && <p className="text-[11px] text-ink-2">{notice}</p>}
    </div>
  );
}
