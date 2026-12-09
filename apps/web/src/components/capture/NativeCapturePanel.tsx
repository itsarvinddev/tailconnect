import type { CaptureStatusResponse } from '@tailassist/protocol';
import { Monitor, Play, Square } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { api } from '../../lib/api';

const FPS_OPTIONS = [15, 30, 60];

/**
 * Host-side control for the native (ffmpeg) capture pipeline.
 *
 * This is the alternative to browser screen sharing: it captures the real OS
 * display plus desktop audio, and feeds every room that is not currently served
 * by the browser screen publisher.
 */
export function NativeCapturePanel() {
  const [status, setStatus] = useState<CaptureStatusResponse | null>(null);
  const [displayId, setDisplayId] = useState('display-0');
  const [fps, setFps] = useState(30);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    try {
      const next = await api.getCaptureStatus();
      setStatus(next);
      setDisplayId((current) => {
        if (next.active_display_id) return next.active_display_id;
        if (next.displays.some((d) => d.id === current)) return current;
        return next.displays[0]?.id ?? current;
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

  const toggle = async () => {
    if (busy) return;
    setBusy(true);
    setNotice(null);
    try {
      const next = status?.streaming
        ? await api.stopCapture()
        : await api.startCapture({
            display_id: displayId,
            target_fps: fps,
            exclude_self_audio: true,
            allow_test_pattern: status?.display_server === 'headless',
          });
      setStatus(next);
      setNotice(
        next.streaming
          ? `Streaming ${next.active_display_id ?? displayId} via ${next.backend}`
          : 'Native capture stopped',
      );
    } catch (err) {
      setNotice(err instanceof Error ? err.message : 'Capture toggle failed');
    } finally {
      setBusy(false);
    }
  };

  const streaming = status?.streaming ?? false;

  return (
    <div className="space-y-3">
      <div className="space-y-1.5 rounded-xl border border-slate-800 bg-slate-950/70 p-3 text-xs">
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Backend</span>
          <span className="font-mono text-slate-200">{status?.backend ?? '—'}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Display server</span>
          <span className="font-mono text-slate-200">{status?.display_server ?? '—'}</span>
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

      {status && !status.capture_ready && (
        <p className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-200">
          {status.permissions_hint ?? 'Native capture is not available on this host.'}
        </p>
      )}

      <label className="block text-xs text-slate-400">
        Display
        <select
          value={displayId}
          onChange={(event) => setDisplayId(event.target.value)}
          className="mt-1 w-full rounded-xl border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-white focus:border-sky-500 focus:outline-none"
        >
          {(status?.displays ?? []).map((display) => (
            <option key={display.id} value={display.id}>
              {display.name} · {display.width}×{display.height}
              {display.primary ? ' (primary)' : ''}
            </option>
          ))}
          {(status?.displays ?? []).length === 0 && <option value="display-0">display-0</option>}
        </select>
      </label>

      <label className="block text-xs text-slate-400">
        Target frame rate
        <select
          value={fps}
          onChange={(event) => setFps(Number(event.target.value))}
          className="mt-1 w-full rounded-xl border border-slate-700 bg-slate-950 px-3 py-1.5 text-xs text-white focus:border-sky-500 focus:outline-none"
        >
          {FPS_OPTIONS.map((option) => (
            <option key={option} value={option}>
              {option} fps
            </option>
          ))}
        </select>
      </label>

      <button
        type="button"
        disabled={busy || (status !== null && !status.capture_ready && !streaming)}
        onClick={() => void toggle()}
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

      <p className="flex items-start gap-1.5 text-[11px] text-slate-500">
        <Monitor className="mt-0.5 h-3 w-3 shrink-0" />
        <span>
          Captures the OS display and desktop audio. Rooms already fed by the browser screen
          publisher are skipped so the two paths never interleave.
        </span>
      </p>

      {notice && <p className="text-[11px] text-slate-300">{notice}</p>}
    </div>
  );
}
