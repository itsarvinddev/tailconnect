import type { CaptureStatusResponse } from '@tailassist/protocol';
import { Monitor, Play, RefreshCw, Square, Volume2, VolumeX } from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { api } from '../../lib/api';
import {
  computeMonitorLayout,
  formatDisplaySummary,
  nextDisplaySelection,
} from '../../lib/displays';
import { t } from '../../lib/i18n';
import { Button } from '../ui/Button';

const FPS_OPTIONS = [15, 30, 60, 120] as const;
const PRESET_FOR_FPS: Record<number, string> = {
  15: 'low',
  30: 'balanced',
  60: 'high',
  120: 'ultra',
};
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
export function NativeCapturePanel({
  roomId,
  onChange,
  onQualityChange,
}: {
  roomId: string;
  onChange: (next: CaptureStatusResponse) => void;
  onQualityChange: (profile: string) => void;
}) {
  const [{ status, displayId }, setCapture] = useState<{
    status: CaptureStatusResponse | null;
    displayId: string;
  }>({ status: null, displayId: 'display-0' });
  const [fps, setFps] = useState<number | null>(null);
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
      opts?: { resetPortalToken?: boolean; codec?: 'auto' | 'h264' | 'vp8' },
    ) => {
      if (busy) return;
      setBusy(true);
      setNotice(null);
      const nextFps = (status?.streaming ? status.target_fps : fps) ?? 60;
      const nextCodec = opts?.codec ?? codec;
      try {
        const next = await api.startCapture({
          room_id: roomId,
          display_id: targetDisplayId,
          target_fps: nextFps,
          codec: nextCodec,
          audio_enabled: audioEnabled,
          exclude_self_audio: excludeSelfAudio,
          allow_test_pattern: status?.display_server === 'headless',
          reset_portal_token: opts?.resetPortalToken ?? false,
        });
        onChange(next);
        if (next.streaming && fps !== null && !status?.streaming)
          onQualityChange(PRESET_FOR_FPS[nextFps]);
        setCapture({ status: next, displayId: next.active_display_id ?? targetDisplayId });
        const picked = next.displays.find(
          (d) => d.id === (next.active_display_id ?? targetDisplayId),
        );
        setNotice(
          next.streaming
            ? `${t('call.presenting')} · ${picked?.name ?? targetDisplayId} · ${nextFps} fps (${(next.active_codec ?? nextCodec).toUpperCase()})`
            : t('call.startError'),
        );
      } catch (err) {
        setNotice(err instanceof Error ? err.message : t('call.startError'));
      } finally {
        setBusy(false);
      }
    },
    [
      audioEnabled,
      busy,
      codec,
      excludeSelfAudio,
      fps,
      status?.display_server,
      status?.streaming,
      status?.target_fps,
      roomId,
      onQualityChange,
      onChange,
    ],
  );

  const stop = useCallback(async () => {
    if (busy) return;
    setBusy(true);
    setNotice(null);
    try {
      const next = await api.stopCapture(roomId);
      onChange(next);
      setCapture((prev) => ({ ...prev, status: next }));
      setNotice(t('call.captureStopped'));
    } catch (err) {
      setNotice(err instanceof Error ? err.message : t('call.stopError'));
    } finally {
      setBusy(false);
    }
  }, [busy, roomId, onChange]);

  const other = !!((status?.streaming || status?.recovering) && status.room_id !== roomId);
  const streaming = !other && !!status?.streaming;
  const selectedFPS = streaming ? status?.target_fps : (fps ?? 60);
  const recovering = !other && !!status?.recovering;
  const canStop = streaming || recovering;
  const isWayland = status?.display_server === 'wayland';
  const displays = status?.displays ?? [];
  const selectedAvailable =
    !!displayId &&
    (status?.display_server !== 'quartz' || displays.some((d) => d.id === displayId));
  const layout = useMemo(() => computeMonitorLayout(displays), [displays]);

  if (other)
    return (
      <p className="rounded-card bg-inset p-4 text-sm text-ink-2">{t('call.shareElsewhere')}</p>
    );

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
        <div className="flex flex-wrap items-center justify-between text-sm">
          <span className="font-semibold text-ink">
            {t('call.displays')} {displays.length > 0 ? `(${displays.length})` : ''}
          </span>
          <span className="text-[13px] text-ink-3">
            {streaming
              ? displays.length > 1
                ? t('call.switchDisplay')
                : t('call.presenting')
              : recovering
                ? t('call.displayWaiting')
                : displays.length
                  ? t('call.select')
                  : null}
          </span>
        </div>

        {layout.tiles.length > 0 ? (
          <>
            <div className="space-y-2">
              {displays.map((display, index) => (
                <Button
                  key={display.id}
                  disabled={busy}
                  aria-pressed={display.id === displayId}
                  onClick={() => handleTileClick(display.id)}
                  block
                  variant={display.id === displayId ? 'quiet' : 'ghost'}
                  className="justify-start! text-left"
                >
                  <span className="shrink-0">{index + 1}</span>
                  <span className="min-w-0">
                    <span className="block">
                      {display.name}
                      {display.primary ? ` · ${t('call.primary')}` : ''}
                    </span>
                    <span className="text-[13px] font-normal tabular-nums text-ink-2">
                      {formatDisplaySummary(display)}
                    </span>
                  </span>
                </Button>
              ))}
            </div>

            <div
              className="relative w-full overflow-hidden rounded-media bg-inset p-1.5"
              style={{
                aspectRatio: `${layout.aspectRatio}`,
                minHeight: '92px',
                maxHeight: '164px',
              }}
            >
              <div className="relative h-full w-full">
                {layout.tiles.map((tile) => {
                  const isSelected = tile.display.id === displayId;
                  const isLive = streaming && tile.display.id === status?.active_display_id;
                  return (
                    <Button
                      key={tile.display.id}
                      disabled={busy}
                      onClick={() => handleTileClick(tile.display.id)}
                      title={`${tile.display.name} (${formatDisplaySummary(tile.display)})`}
                      style={{
                        left: `${tile.leftPct}%`,
                        top: `${tile.topPct}%`,
                        width: `${tile.widthPct}%`,
                        height: `${tile.heightPct}%`,
                      }}
                      aria-label={`${tile.display.name} (${formatDisplaySummary(tile.display)})`}
                      aria-pressed={isSelected}
                      variant="ghost"
                      className="absolute min-h-0! min-w-0! overflow-hidden rounded-media! p-1! focus-visible:outline-offset-[-3px]"
                    >
                      <span
                        className={`flex h-full w-full min-w-0 flex-col items-center justify-center overflow-hidden rounded-media p-1 text-[13px] ${isLive ? 'bg-live-soft text-live-text' : isSelected ? 'bg-accent-soft text-accent-text' : 'bg-surface text-ink'}`}
                      >
                        <span className="flex max-w-full items-center gap-1">
                          {tile.index + 1}
                          {isLive && <span className="size-2 rounded-full bg-live" />}
                        </span>
                        <span className="max-w-full truncate">{tile.display.name}</span>
                      </span>
                    </Button>
                  );
                })}
              </div>
            </div>
          </>
        ) : (
          <div className="py-4 text-center text-[13px] text-ink-3">
            {status ? t('call.noDisplay') : t('common.loading')}
          </div>
        )}
      </div>

      {status && !status.capture_ready && (
        <p
          data-selectable
          className="rounded-media bg-warn-soft px-3 py-2 text-[13px] text-warn-text"
        >
          {status.permissions_hint ?? t('call.noCapture')}
        </p>
      )}

      {/* {t('hud.fps')} Segmented Control */}
      <div className="space-y-1.5">
        <span className="block text-[13px] text-ink-3">{t('hud.fps')}</span>
        <div className="grid grid-cols-4 gap-1 rounded-full bg-inset p-1">
          {FPS_OPTIONS.map((option) => (
            <Button
              key={option}
              disabled={busy}
              onClick={() => {
                setFps(option);
                if (streaming) {
                  onQualityChange(PRESET_FOR_FPS[option]);
                }
              }}
              aria-pressed={selectedFPS === option}
              variant={selectedFPS === option ? 'quiet' : 'ghost'}
              className="min-w-0 px-2! tabular-nums"
            >
              {option} fps
            </Button>
          ))}
        </div>
      </div>

      {/* Video Codec Segmented Control */}
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center justify-between text-[13px]">
          <span className="text-ink-3">{t('hud.encoder')}</span>
          {status?.active_codec && (
            <span className="tabular-nums text-[13px] uppercase text-accent-text">
              {status.active_codec}
            </span>
          )}
        </div>
        <div className="grid grid-cols-3 gap-1 rounded-full bg-inset p-1">
          {CODEC_OPTIONS.map((option) => (
            <Button
              key={option.value}
              disabled={busy}
              onClick={() => {
                setCodec(option.value);
                if (streaming) {
                  void startWith(displayId, { codec: option.value });
                }
              }}
              aria-pressed={codec === option.value}
              variant={codec === option.value ? 'quiet' : 'ghost'}
              className="min-w-0 px-2! tabular-nums"
            >
              {option.value === 'auto' ? t('quality.auto') : option.label}
            </Button>
          ))}
        </div>
      </div>

      {/* Audio Loopback & {t('call.echo')} Hairline Rows */}
      <div className="divide-y divide-line border-y border-line text-sm">
        <div className="flex flex-wrap items-center justify-between gap-2 py-2.5">
          <div className="flex items-center gap-2">
            {audioEnabled ? (
              <Volume2 className="size-4 text-ink-2" />
            ) : (
              <VolumeX className="size-4 text-ink-3" />
            )}
            <span className="text-ink-2">{t('call.audio')}</span>
          </div>
          <div className="flex items-center gap-2">
            <span
              className={`tabular-nums text-[13px] ${
                status?.audio_ready ? 'text-live-text' : 'text-warn-text'
              }`}
            >
              {status?.audio_ready ? t('host.ready') : t('call.unavailable')}
            </span>
            <Button
              role="switch"
              aria-checked={audioEnabled}
              aria-label={t('call.audio')}
              onClick={() => setAudioEnabled((v) => !v)}
              variant={audioEnabled ? 'primary' : 'quiet'}
            >
              {t(audioEnabled ? 'common.on' : 'common.off')}
            </Button>
          </div>
        </div>

        {audioEnabled && (
          <div className="flex flex-wrap items-center justify-between gap-2 py-2.5">
            <label
              htmlFor="echo-excl"
              className="flex min-h-11 flex-1 cursor-pointer items-center text-ink-2"
            >
              {t('call.echo')}
            </label>
            <input
              id="echo-excl"
              type="checkbox"
              checked={excludeSelfAudio}
              onChange={(e) => setExcludeSelfAudio(e.target.checked)}
              className="size-4 accent-accent"
            />
          </div>
        )}
      </div>

      {/* Primary Capture Action */}
      <div className="space-y-2">
        <Button
          disabled={busy || (!canStop && (!status?.capture_ready || !selectedAvailable))}
          title={
            busy
              ? t('common.loading')
              : !canStop && !status?.capture_ready
                ? t('call.noCapture')
                : !canStop && !selectedAvailable
                  ? t('call.select')
                  : undefined
          }
          onClick={() => void (canStop ? stop() : startWith(displayId))}
          variant="primary"
          block
        >
          {canStop ? (
            <>
              <Square className="size-4" />
              {t('call.stopCapture')}
            </>
          ) : (
            <>
              <Play className="size-4" />
              {t('call.startCapture')}
            </>
          )}
        </Button>

        {streaming && isWayland && (
          <Button
            disabled={busy}
            onClick={() => void startWith(displayId, { resetPortalToken: true })}
            block
          >
            <RefreshCw className="size-4" />
            {t('call.wayland')}
          </Button>
        )}
      </div>

      {/* Hairline Telemetry Specs */}
      <div className="divide-y divide-line border-t border-line text-[13px]">
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.videoBackend')}</span>
          <span className="tabular-nums text-ink">{status?.backend ?? '—'}</span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.server')}</span>
          <span className="tabular-nums text-ink">{status?.display_server ?? '—'}</span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.audioBackend')}</span>
          <span className="tabular-nums text-ink">{status?.audio_backend ?? '—'}</span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.excluded')}</span>
          <span className="tabular-nums text-ink">{status?.audio_exclusion_mode ?? '—'}</span>
        </div>
        <div className="flex flex-wrap items-center justify-between py-1.5">
          <span className="text-ink-3">{t('call.frames')}</span>
          <span className="tabular-nums text-ink">
            {(status?.frames_sent ?? 0).toLocaleString()}
          </span>
        </div>
        {status?.hardware_encoders && status.hardware_encoders.length > 0 && (
          <div className="flex flex-wrap items-center justify-between py-1.5">
            <span className="text-ink-3">{t('call.hardware')}</span>
            <span className="tabular-nums text-ink">{status.hardware_encoders.join(', ')}</span>
          </div>
        )}
      </div>

      <p className="flex items-start gap-1.5 text-[13px] leading-relaxed text-ink-3">
        <Monitor className="mt-0.5 size-4 shrink-0" />
        <span>{t('call.nativeHint')}</span>
      </p>

      {notice && (
        <p data-selectable className="text-[13px] text-ink-2">
          {notice}
        </p>
      )}
    </div>
  );
}
