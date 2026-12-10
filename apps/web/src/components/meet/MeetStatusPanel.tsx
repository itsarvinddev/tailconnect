import type { MeetStatusResponse } from '@tailassist/protocol';
import { Activity, Mic, MicOff, PhoneOff, Users, Video, VideoOff } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, type RoomAuthParams } from '../../lib/api';
import {
  IncomingAudioDenoiser,
  isNoiseSuppressionSupported,
  type NoiseSuppressionMode,
} from '../../lib/audio/noiseSuppression';
import { t } from '../../lib/i18n';
import { participantInitials, resolveParticipantLabel } from '../../lib/meet';
import type { MeetLocalState, MeetPeerStream } from '../../lib/webrtc';

export interface MeetStatusPanelProps {
  roomId: string;
  auth?: RoomAuthParams;
  selfLabel: string;
  localMeet: MeetLocalState;
  remotePeers: MeetPeerStream[];
  onToggleMic: () => void;
  onToggleCam: () => void;
  onLeaveMeet: () => void;
  /** Current AI noise-suppression mode; omit to hide the control. */
  noiseMode?: NoiseSuppressionMode;
  onNoiseModeChange?: (mode: NoiseSuppressionMode) => void;
  /** False when AudioWorklet/WASM suppression is unavailable in this context. */
  noiseSupported?: boolean;
  /** Discord-style local denoising of incoming remote peer voice streams. */
  cleanIncoming?: boolean;
  onToggleCleanIncoming?: () => void;
}

/**
 * Keeps remote Meet audio streams playing cleanly even when the Meet side
 * drawer is collapsed so voice calls never cut out while working on the screen.
 */
export function MeetAudioRenderer({
  peers,
  cleanIncoming = false,
}: {
  peers: MeetPeerStream[];
  cleanIncoming?: boolean;
}) {
  return (
    <div className="sr-only" aria-hidden="true">
      {peers
        .filter((p) => p.hasAudio)
        .map((peer) => (
          <HiddenPeerAudio key={peer.peerId} stream={peer.stream} cleanIncoming={cleanIncoming} />
        ))}
    </div>
  );
}

function HiddenPeerAudio({
  stream,
  cleanIncoming,
}: {
  stream: MediaStream;
  cleanIncoming: boolean;
}) {
  const playbackRef = useRef<HTMLAudioElement | null>(null);
  const sinkRef = useRef<HTMLAudioElement | null>(null);

  useEffect(() => {
    const el = playbackRef.current;
    if (!el) return;

    if (!cleanIncoming || !isNoiseSuppressionSupported()) {
      el.srcObject = stream;
      void el.play().catch(() => {});
      return;
    }

    // Chromium requires a muted <audio> sink bound to a remote WebRTC stream
    // so packets pump into AudioContext.createMediaStreamSource().
    const sink = sinkRef.current;
    if (sink) {
      sink.srcObject = stream;
      void sink.play().catch(() => {});
    }

    let cancelled = false;
    const denoiser = new IncomingAudioDenoiser();

    void denoiser.attach(stream).then((cleanedStream) => {
      if (cancelled) {
        void denoiser.dispose();
        return;
      }
      el.srcObject = cleanedStream;
      void el.play().catch(() => {});
    });

    return () => {
      cancelled = true;
      void denoiser.dispose();
      if (sink) {
        sink.srcObject = null;
      }
    };
  }, [stream, cleanIncoming]);

  return (
    <>
      {cleanIncoming && <audio ref={sinkRef} autoPlay playsInline muted />}
      {/* biome-ignore lint/a11y/useMediaCaption: live peer-to-peer voice stream */}
      <audio ref={playbackRef} autoPlay playsInline />
    </>
  );
}

/**
 * Tracks real-time voice energy via Web Audio AnalyserNode to highlight the
 * active speaker tile cleanly without modifying audio playback.
 */
function useSpeakingIndicator(stream: MediaStream | null, enabled: boolean): boolean {
  const [speaking, setSpeaking] = useState(false);

  useEffect(() => {
    if (!stream || !enabled || stream.getAudioTracks().length === 0) {
      setSpeaking(false);
      return;
    }
    const AudioCtx = window.AudioContext;
    if (!AudioCtx) return;

    let ctx: AudioContext | null = null;
    let rafId = 0;
    try {
      ctx = new AudioCtx();
      const source = ctx.createMediaStreamSource(stream);
      const analyser = ctx.createAnalyser();
      analyser.fftSize = 256;
      source.connect(analyser);
      const data = new Uint8Array(analyser.frequencyBinCount);

      const sample = () => {
        analyser.getByteTimeDomainData(data);
        let sum = 0;
        for (let i = 0; i < data.length; i++) {
          const v = (data[i] - 128) / 128;
          sum += v * v;
        }
        const rms = Math.sqrt(sum / data.length);
        setSpeaking(rms > 0.035);
        rafId = window.setTimeout(sample, 140);
      };
      sample();
    } catch {
      setSpeaking(false);
    }

    return () => {
      if (rafId) window.clearTimeout(rafId);
      if (ctx) {
        void ctx.close().catch(() => {});
      }
    };
  }, [stream, enabled]);

  return speaking;
}

function ParticipantTile({
  label,
  stream,
  hasVideo,
  hasAudio,
  isSelf = false,
}: {
  label: string;
  stream: MediaStream | null;
  hasVideo: boolean;
  hasAudio: boolean;
  isSelf?: boolean;
}) {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const speaking = useSpeakingIndicator(stream, hasAudio);

  useEffect(() => {
    const el = videoRef.current;
    if (!el) return;
    el.srcObject = hasVideo ? stream : null;
    if (hasVideo && stream) {
      void el.play().catch(() => {});
    }
  }, [stream, hasVideo]);

  return (
    <div
      className={`relative flex aspect-video items-center justify-center overflow-hidden rounded-md border bg-inset transition ${
        speaking ? 'border-accent ring-1 ring-accent' : 'border-line'
      }`}
    >
      {hasVideo ? (
        <video
          ref={videoRef}
          autoPlay
          playsInline
          muted
          className={`h-full w-full object-cover ${isSelf ? '-scale-x-100' : ''}`}
        />
      ) : (
        <div
          className={`flex h-10 w-10 items-center justify-center rounded-full text-xs font-semibold ${
            speaking
              ? 'bg-accent-soft text-accent-text ring-1 ring-accent'
              : 'bg-surface-active text-ink'
          }`}
        >
          {participantInitials(label)}
        </div>
      )}

      <div className="absolute right-1.5 bottom-1.5 left-1.5 flex items-center justify-between gap-1 rounded bg-dock px-2 py-0.5 text-[10.5px] backdrop-blur-xs">
        <span className="truncate font-medium text-ink">
          {label}
          {isSelf ? ' (You)' : ''}
        </span>
        {hasAudio ? (
          <Mic className={`h-3 w-3 shrink-0 ${speaking ? 'text-accent-text' : 'text-ink-3'}`} />
        ) : (
          <MicOff className="h-3 w-3 shrink-0 text-danger-text" />
        )}
      </div>
    </div>
  );
}

/**
 * Interactive Host & Viewer Meet Voice/Video Panel backed by the embedded
 * zero-transcode Pion HostMiniSFU (up to 6 participants).
 */
export function MeetStatusPanel({
  roomId,
  auth,
  selfLabel,
  localMeet,
  remotePeers,
  onToggleMic,
  onToggleCam,
  onLeaveMeet,
  noiseMode,
  onNoiseModeChange,
  noiseSupported = true,
  cleanIncoming = false,
  onToggleCleanIncoming,
}: MeetStatusPanelProps) {
  const [status, setStatus] = useState<MeetStatusResponse | null>(null);
  const [error, setError] = useState<string | null>(null);

  const authParticipantId = auth?.participantId ?? '';
  const authToken = auth?.token ?? '';

  const refresh = useCallback(async () => {
    if (!roomId) return;
    try {
      const reqAuth =
        authParticipantId && authToken
          ? { participantId: authParticipantId, token: authToken }
          : undefined;
      setStatus(await api.getMeetStatus(roomId, reqAuth));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Unable to read Meet status');
    }
  }, [roomId, authParticipantId, authToken]);

  useEffect(() => {
    void refresh();
    const timer = window.setInterval(() => void refresh(), 3000);
    return () => window.clearInterval(timer);
  }, [refresh]);

  const inCall = localMeet.joined || localMeet.micOn || localMeet.camOn;

  return (
    <div className="space-y-3.5">
      {/* Voice / Video Call Controls */}
      <div className="flex items-center gap-1.5">
        <button
          type="button"
          onClick={onToggleMic}
          className={`flex h-8 flex-1 items-center justify-center gap-1.5 rounded-md border text-xs font-medium transition ${
            localMeet.micOn
              ? 'border-accent-border bg-accent-soft text-accent-text'
              : 'ta-control-shadow border-line-strong bg-surface text-ink hover:bg-surface-hover'
          }`}
        >
          {localMeet.micOn ? <Mic className="h-3.5 w-3.5" /> : <MicOff className="h-3.5 w-3.5" />}
          {localMeet.micOn ? 'Mic On' : 'Mic Off'}
        </button>

        <button
          type="button"
          onClick={onToggleCam}
          className={`flex h-8 flex-1 items-center justify-center gap-1.5 rounded-md border text-xs font-medium transition ${
            localMeet.camOn
              ? 'border-accent-border bg-accent-soft text-accent-text'
              : 'ta-control-shadow border-line-strong bg-surface text-ink hover:bg-surface-hover'
          }`}
        >
          {localMeet.camOn ? (
            <Video className="h-3.5 w-3.5" />
          ) : (
            <VideoOff className="h-3.5 w-3.5" />
          )}
          {localMeet.camOn ? 'Cam On' : 'Cam Off'}
        </button>

        {inCall && (
          <button
            type="button"
            aria-label="Leave voice and video"
            title="Stop mic & camera"
            onClick={onLeaveMeet}
            className="flex h-8 w-8 items-center justify-center rounded-md bg-danger-soft text-danger-text transition hover:bg-danger hover:text-white"
          >
            <PhoneOff className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {onNoiseModeChange && noiseMode && (
        <label className="flex items-center justify-between gap-2 text-[11px] text-ink-3">
          <span>{t('meet.noiseSuppression')}</span>
          <select
            value={noiseMode}
            disabled={!noiseSupported}
            onChange={(event) => onNoiseModeChange(event.target.value as NoiseSuppressionMode)}
            className="rounded border border-line-strong bg-surface px-2 py-1 text-[11px] text-ink focus:border-accent focus:outline-none disabled:opacity-50"
          >
            <option value="off">{t('meet.noise.off')}</option>
            <option value="rnnoise">{t('meet.noise.rnnoise')}</option>
            <option value="rnnoise_gate">{t('meet.noise.rnnoise_gate')}</option>
            <option value="gtcrn">{t('meet.noise.gtcrn')}</option>
          </select>
        </label>
      )}

      {onNoiseModeChange && noiseMode && noiseMode !== 'off' && (
        <p className="text-[10.5px] text-ink-3">
          {noiseSupported ? t('meet.noise.hint') : t('meet.noise.unsupported')}
        </p>
      )}

      {onToggleCleanIncoming && (
        <div className="flex items-center justify-between gap-2 border-t border-line pt-2.5 text-[11.5px]">
          <span className="text-ink-2">{t('meet.cleanIncoming')}</span>
          <button
            type="button"
            role="switch"
            aria-checked={cleanIncoming}
            aria-label={t('meet.cleanIncoming')}
            disabled={!noiseSupported}
            onClick={onToggleCleanIncoming}
            className={`relative h-[18px] w-8 shrink-0 rounded-full border transition disabled:opacity-45 ${
              cleanIncoming ? 'border-accent bg-accent' : 'border-line-strong bg-surface-active'
            }`}
          >
            <span
              className={`block h-3 w-3 rounded-full bg-white transition-transform ${
                cleanIncoming ? 'translate-x-3.5' : 'translate-x-0.5'
              }`}
            />
          </button>
        </div>
      )}

      {localMeet.error && (
        <p className="rounded-md bg-warn-soft px-3 py-2 text-[11px] text-warn-text">
          {localMeet.error}
        </p>
      )}

      {/* Participant Grid */}
      <div className="grid grid-cols-1 gap-2">
        {inCall && (
          <ParticipantTile
            label={selfLabel}
            stream={localMeet.localStream}
            hasVideo={localMeet.camOn}
            hasAudio={localMeet.micOn}
            isSelf
          />
        )}

        {remotePeers.map((peer) => (
          <ParticipantTile
            key={peer.peerId}
            label={resolveParticipantLabel(peer.peerId, status?.participants)}
            stream={peer.stream}
            hasVideo={peer.hasVideo}
            hasAudio={peer.hasAudio}
          />
        ))}

        {!inCall && remotePeers.length === 0 && (
          <div className="rounded-md border border-dashed border-line-strong bg-inset px-3 py-6 text-center">
            <Users className="mx-auto h-4.5 w-4.5 text-ink-3" />
            <p className="mt-2 text-xs font-medium text-ink">No active voice or video</p>
            <p className="mt-1 text-[11px] text-ink-3">
              Turn on Mic or Cam above to join the Mini-SFU call (up to {status?.max_peers ?? 6}{' '}
              peers).
            </p>
          </div>
        )}
      </div>

      {/* Hairline Mini-SFU Telemetry */}
      <div className="divide-y divide-line border-t border-line text-[11.5px]">
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Mini-SFU peers</span>
          <span className="font-mono text-ink">
            {status?.peer_count ?? 0} / {status?.max_peers ?? 6}
          </span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Active tracks</span>
          <span className="font-mono text-ink">{status?.active_track_count ?? 0}</span>
        </div>
        <div className="flex items-center justify-between py-1.5">
          <span className="text-ink-3">Forwarded RTP</span>
          <span className="font-mono text-ink">
            {(status?.forwarded_packets ?? 0).toLocaleString()}
          </span>
        </div>
      </div>

      {error && (
        <p className="flex items-center gap-1.5 text-[11px] text-warn-text">
          <Activity className="h-3 w-3" />
          {error}
        </p>
      )}
    </div>
  );
}
