import type { CaptureStatusResponse } from '@tailassist/protocol';
import { Monitor, Play, RefreshCw, Square, Volume2, VolumeX } from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { api } from '../../lib/api';
import { computeMonitorLayout, formatDisplaySummary } from '../../lib/displays';

const FPS_OPTIONS = [15, 30, 60];
const CODEC_OPTIONS: Array<{ value: 'auto' | 'h264' | 'vp8'; label: string }> = [
  { value: 'auto', label: 'Auto' },
  { value: 'h264', label: 'H.264 (HW)' },
  { value: 'vp8', label: 'VP8' },
];

/**
 * Host-side control for the native capture pipeline (Wayland ScreenCast Portal
 * + PipeWire, X11, macOS AVFoundation, Windows DXGI/GDI) with proportional
 * multi-monitor selection and desktop audio loopback + echo exclusion controls.
 */
export function NativeCapturePanel() {
  const [status, setStatus] = useState<CaptureStatusResponse | null>(null);
  const [displayId, setDisplayId] = useState('display-0');
  const [fps, setFps] = useState(30);
  const [codec, setCodec] = useState<'auto' | 'h264' | 'vp8'>('auto');
  const [audioEnabled, setAudioEnabled] = useState(true);
  const [excludeSelfAudio, setExcludeSelfAudio] = useState(true);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const next = await api.getCaptureStatus();
      setStatus(next);
      setDisplayId((current) => {
        if (next.streaming && next.active_display_id) return next.active_display_id;
        if (next.displays.some((d) => d.id === current)) return current;
        return next.active_display_id || next.displays[0]?.id || current;
      });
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
        setStatus(next);
        setDisplayId(next.active_display_id ?? targetDisplayId);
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
      setStatus(next);
      setNotice('Native capture stopped');
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Capture stop failed');
    } finally {
      setBusy(false);
    }
  }, [busy]);

  const streaming = status?.streaming ?? false;
  const isWayland = status?.display_server === 'wayland';
  const displays = status?.displays ?? [];
  const layout = useMemo(() => computeMonitorLayout(displays), [displays]);

  const handleTileClick = (id: string) => {
    setDisplayId(id);
    if (streaming && id !== status?.active_display_id) {
      void startWith(id, { resetPortalToken: isWayland });
    }
  };

  return (
    <div className="space-y-3">
      {/* Proportional Interactive Multi-Monitor Map */}
      <div className="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 p-3">
        <div className="flex items-center justify-between text-xs">
          <span className="font-medium text-slate-200">
            Displays {displays.length > 0 ? `(${displays.length})` : ''}
          </span>
          <span className="text-[11px] text-slate-400">
            {streaming
              ? displays.length > 1
                ? 'Click another monitor to switch live'
                : 'Streaming active display'
              : 'Click a monitor to target'}
          </span>
        </div>

        {layout.tiles.length > 0 ? (
          <div
            className="relative w-full overflow-hidden rounded-lg border border-slate-800/80 bg-slate-900/60 p-1.5"
            style={{ aspectRatio: `${layout.aspectRatio}`, minHeight: '96px', maxHeight: '176px' }}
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
                      className={`flex h-full w-full flex-col justify-between rounded-lg border p-2 transition ${
                        isLive
                          ? 'border-emerald-400 bg-emerald-500/15 ring-1 ring-emerald-400/40'
                          : isSelected
                            ? 'border-sky-400 bg-sky-500/15 ring-1 ring-sky-400/30'
                            : 'border-slate-700 bg-slate-950/90 hover:border-slate-500'
                      }`}
                    >
                      <div className="flex items-center justify-between gap-1">
                        <span
                          className={`inline-flex h-4 min-w-4 items-center justify-center rounded px-1 font-mono text-[10px] font-bold ${
                            isLive
                              ? 'bg-emerald-400 text-slate-950'
                              : isSelected
                                ? 'bg-sky-400 text-slate-950'
                                : 'bg-slate-800 text-slate-300'
                          }`}
                        >
                          {tile.index + 1}
                        </span>
                        {isLive ? (
                          <span className="inline-flex items-center gap-1 rounded-full bg-emerald-500/20 px-1.5 py-0.5 text-[9px] font-semibold uppercase tracking-wide text-emerald-300">
                            <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-400" />
                            Live
                          </span>
                        ) : tile.display.primary ? (
                          <span className="rounded bg-slate-800/90 px-1 py-0.5 text-[9px] font-medium text-slate-300">
                            Primary
                          </span>
                        ) : null}
                      </div>
                      <div className="min-w-0">
                        <p className="truncate text-[11px] font-semibold text-white">
                          {tile.display.name}
                        </p>
                        <p className="truncate font-mono text-[10px] text-slate-400">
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
          <div className="rounded-lg border border-slate-800 bg-slate-900/50 px-3 py-4 text-center text-[11px] text-slate-400">
            Detecting host displays...
          </div>
        )}
      </div>

      {status && !status.capture_ready && (
        <p className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-200">
          {status.permissions_hint ?? 'Native capture is not available on this host.'}
        </p>
      )}

      {/* Target FPS Segmented Selector */}
      <div className="space-y-1.5">
        <span className="block text-xs text-slate-400">Target frame rate</span>
        <div className="grid grid-cols-3 gap-1.5 rounded-xl border border-slate-800 bg-slate-950/70 p-1">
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
              className={`rounded-lg py-1.5 text-xs font-medium transition ${
                fps === option
                  ? 'bg-sky-500 text-slate-950'
                  : 'text-slate-300 hover:bg-slate-800 hover:text-white'
              }`}
            >
              {option} fps
            </button>
          ))}
        </div>
      </div>

      {/* Video Codec Segmented Selector */}
      <div className="space-y-1.5">
        <div className="flex items-center justify-between text-xs">
          <span className="text-slate-400">Video codec</span>
          {status?.active_codec && (
            <span className="font-mono text-[10px] uppercase text-sky-300">
              active: {status.active_codec}
            </span>
          )}
        </div>
        <div className="grid grid-cols-3 gap-1.5 rounded-xl border border-slate-800 bg-slate-950/70 p-1">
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
              className={`rounded-lg py-1.5 text-xs font-medium transition ${
                codec === option.value
                  ? 'bg-sky-500 text-slate-950'
                  : 'text-slate-300 hover:bg-slate-800 hover:text-white'
              }`}
            >
              {option.label}
            </button>
          ))}
        </div>
      </div>

      {/* Desktop Audio Loopback + Echo Exclusion Controls */}
      <div className="space-y-2 rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-xs">
        <div className="flex items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            {audioEnabled ? (
              <Volume2 className="h-3.5 w-3.5 text-emerald-400" />
            ) : (
              <VolumeX className="h-3.5 w-3.5 text-slate-500" />
            )}
            <span className="font-medium text-slate-200">Desktop audio</span>
          </div>
          <div className="flex items-center gap-2">
            <span
              className={`rounded-full px-2 py-0.5 font-mono text-[10px] ${
                status?.audio_ready
                  ? 'border border-emerald-500/30 bg-emerald-500/10 text-emerald-300'
                  : 'border border-amber-500/30 bg-amber-500/10 text-amber-200'
              }`}
            >
              {status?.audio_ready ? 'ready' : 'no loopback'}
            </span>
            <button
              type="button"
              role="switch"
              aria-checked={audioEnabled}
              aria-label="Toggle desktop audio capture"
              onClick={() => setAudioEnabled((v) => !v)}
              className={`relative h-5 w-9 rounded-full transition ${
                audioEnabled ? 'bg-emerald-500' : 'bg-slate-700'
              }`}
            >
              <span
                className={`block h-3.5 w-3.5 rounded-full bg-white transition-transform ${
                  audioEnabled ? 'translate-x-4.5' : 'translate-x-1'
                }`}
              />
            </button>
          </div>
        </div>

        {audioEnabled && (
          <label className="flex cursor-pointer items-center gap-2 text-[11px] text-slate-300">
            <input
              type="checkbox"
              checked={excludeSelfAudio}
              onChange={(e) => setExcludeSelfAudio(e.target.checked)}
              className="h-3.5 w-3.5 rounded border-slate-600 bg-slate-900 accent-sky-500"
            />
            <span>Exclude TailAssist Meet audio (prevent voice echo)</span>
          </label>
        )}
      </div>

      {/* Primary Capture Controls */}
      <div className="flex flex-col gap-2">
        <button
          type="button"
          disabled={busy || (status !== null && !status.capture_ready && !streaming)}
          onClick={() => void (streaming ? stop() : startWith(displayId))}
          className={`flex w-full items-center justify-center gap-2 rounded-xl px-3 py-2 text-xs font-semibold transition disabled:opacity-50 ${
            streaming
              ? 'border border-rose-500/40 bg-rose-500/15 text-rose-200 hover:bg-rose-500/25'
              : 'bg-sky-500 text-slate-950 hover:bg-sky-400'
          }`}
        >
          {streaming ? (
            <>
              <Square className="h-3.5 w-3.5" />
              Stop native capture
            </>
          ) : (
            <>
              <Play className="h-3.5 w-3.5" />
              Start native capture
            </>
          )}
        </button>

        {streaming && isWayland && (
          <button
            type="button"
            disabled={busy}
            onClick={() => void startWith(displayId, { resetPortalToken: true })}
            className="flex w-full items-center justify-center gap-1.5 rounded-xl border border-slate-700 bg-slate-900 px-3 py-1.5 text-xs font-medium text-slate-200 transition hover:border-sky-500/50 hover:text-white disabled:opacity-50"
          >
            <RefreshCw className="h-3.5 w-3.5" />
            Switch Wayland monitor / window
          </button>
        )}
      </div>

      {/* Compact Pipeline Telemetry */}
      <div className="space-y-1.5 rounded-xl border border-slate-800/80 bg-slate-950/50 p-3 text-[11px]">
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Video backend</span>
          <span className="font-mono text-slate-200">{status?.backend ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Display server</span>
          <span className="font-mono text-slate-200">{status?.display_server ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Audio backend</span>
          <span className="font-mono text-slate-200">{status?.audio_backend ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Audio exclusion</span>
          <span className="font-mono text-slate-200">{status?.audio_exclusion_mode ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Frames sent</span>
          <span className="font-mono text-slate-200">
            {(status?.frames_sent ?? 0).toLocaleString()}
          </span>
        </div>
        {status?.hardware_encoders && status.hardware_encoders.length > 0 && (
          <div className="flex items-center justify-between">
            <span className="text-slate-400">Encoders</span>
            <span className="font-mono text-slate-200">{status.hardware_encoders.join(', ')}</span>
          </div>
        )}
      </div>

      <p className="flex items-start gap-1.5 text-[11px] text-slate-500">
        <Monitor className="mt-0.5 h-3 w-3 shrink-0" />
        <span>
          Captures the selected OS display and desktop audio natively. Rooms already served by the
          browser screen publisher are skipped automatically.
        </span>
      </p>

      {notice && <p className="text-[11px] text-slate-300">{notice}</p>}
    </div>
  );
}
