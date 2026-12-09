import type { MeetStatusResponse } from '@tailassist/protocol';
import { Activity, Mic, MicOff, PhoneOff, Users, Video, VideoOff } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, type RoomAuthParams } from '../../lib/api';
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
}

/**
 * Keeps remote Meet audio streams playing cleanly even when the Meet side
 * drawer is collapsed so voice calls never cut out while working on the screen.
 */
export function MeetAudioRenderer({ peers }: { peers: MeetPeerStream[] }) {
  return (
    <div className="sr-only" aria-hidden="true">
      {peers
        .filter((p) => p.hasAudio)
        .map((peer) => (
          <HiddenPeerAudio key={peer.peerId} stream={peer.stream} />
        ))}
    </div>
  );
}

function HiddenPeerAudio({ stream }: { stream: MediaStream }) {
  const audioRef = useRef<HTMLAudioElement | null>(null);
  useEffect(() => {
    const el = audioRef.current;
    if (!el) return;
    el.srcObject = stream;
    void el.play().catch(() => {});
  }, [stream]);
  // biome-ignore lint/a11y/useMediaCaption: live peer-to-peer voice stream
  return <audio ref={audioRef} autoPlay playsInline />;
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
      className={`relative flex aspect-video items-center justify-center overflow-hidden rounded-xl border bg-slate-950 transition ${
        speaking ? 'border-emerald-400 ring-2 ring-emerald-400/40' : 'border-slate-800'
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
        <div className="flex flex-col items-center gap-1.5">
          <div
            className={`flex h-11 w-11 items-center justify-center rounded-full text-xs font-bold ${
              speaking
                ? 'bg-emerald-500/20 text-emerald-200 ring-2 ring-emerald-400'
                : 'bg-slate-800 text-slate-200'
            }`}
          >
            {participantInitials(label)}
          </div>
        </div>
      )}

      <div className="absolute right-2 bottom-1.5 left-2 flex items-center justify-between gap-1 rounded-lg bg-slate-950/75 px-2 py-0.5 text-[10px] backdrop-blur-xs">
        <span className="truncate font-medium text-slate-100">
          {label}
          {isSelf ? ' (You)' : ''}
        </span>
        {hasAudio ? (
          <Mic className={`h-3 w-3 shrink-0 ${speaking ? 'text-emerald-400' : 'text-slate-400'}`} />
        ) : (
          <MicOff className="h-3 w-3 shrink-0 text-rose-400" />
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
    <div className="space-y-3">
      {/* Voice / Video Call Controls */}
      <div className="flex items-center gap-1.5">
        <button
          type="button"
          onClick={onToggleMic}
          className={`flex flex-1 items-center justify-center gap-1.5 rounded-xl px-2.5 py-2 text-xs font-semibold transition ${
            localMeet.micOn
              ? 'border border-emerald-500/40 bg-emerald-500/15 text-emerald-200 hover:bg-emerald-500/25'
              : 'border border-slate-700 bg-slate-950 text-slate-200 hover:bg-slate-800'
          }`}
        >
          {localMeet.micOn ? <Mic className="h-3.5 w-3.5" /> : <MicOff className="h-3.5 w-3.5" />}
          {localMeet.micOn ? 'Mic On' : 'Mic Off'}
        </button>

        <button
          type="button"
          onClick={onToggleCam}
          className={`flex flex-1 items-center justify-center gap-1.5 rounded-xl px-2.5 py-2 text-xs font-semibold transition ${
            localMeet.camOn
              ? 'border border-sky-500/40 bg-sky-500/15 text-sky-200 hover:bg-sky-500/25'
              : 'border border-slate-700 bg-slate-950 text-slate-200 hover:bg-slate-800'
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
            className="rounded-xl border border-rose-500/40 bg-rose-500/15 p-2 text-rose-200 transition hover:bg-rose-500/25"
          >
            <PhoneOff className="h-3.5 w-3.5" />
          </button>
        )}
      </div>

      {localMeet.error && (
        <p className="rounded-xl border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-[11px] text-amber-200">
          {localMeet.error}
        </p>
      )}

      {/* Interactive Participant Video / Audio Grid */}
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
          <div className="rounded-xl border border-dashed border-slate-800 bg-slate-950/40 px-3 py-6 text-center">
            <Users className="mx-auto h-5 w-5 text-slate-500" />
            <p className="mt-2 text-xs font-medium text-slate-300">No active voice or video yet</p>
            <p className="mt-1 text-[11px] text-slate-500">
              Turn on Mic or Cam above to start a P2P / Mini-SFU call (up to{' '}
              {status?.max_peers ?? 6} people).
            </p>
          </div>
        )}
      </div>

      {/* Compact Host Mini-SFU Telemetry Footer */}
      <div className="space-y-1 rounded-xl border border-slate-800 bg-slate-950/70 p-2.5 text-[11px]">
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Mini-SFU peers</span>
          <span className="font-mono text-slate-200">
            {status?.peer_count ?? 0} / {status?.max_peers ?? 6}
          </span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Active tracks</span>
          <span className="font-mono text-slate-200">{status?.active_track_count ?? 0}</span>
        </div>
        <div className="flex items-center justify-between">
          <span className="text-slate-400">Forwarded RTP</span>
          <span className="font-mono text-slate-200">
            {(status?.forwarded_packets ?? 0).toLocaleString()}
          </span>
        </div>
      </div>

      {error && (
        <p className="flex items-center gap-1.5 text-[11px] text-amber-300">
          <Activity className="h-3 w-3" />
          {error}
        </p>
      )}
    </div>
  );
}
