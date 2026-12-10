import { Mic, MicOff, Pin, PinOff, Users, Video } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { t } from '../../lib/i18n';
import { participantInitials } from '../../lib/meet';
import {
  computeGalleryGridCols,
  type MeetStageParticipant,
  resolveSpotlight,
} from '../../lib/meetLayout';

export interface MeetStageGridProps {
  mode: 'grid' | 'spotlight';
  participants: MeetStageParticipant[];
  pinnedId: string | null;
  onTogglePin: (participantId: string) => void;
  onJoinMic?: () => void;
  onJoinCam?: () => void;
}

function useLiveSpeaking(
  stream: MediaStream | null,
  enabled: boolean,
  onSpeakingChange?: (speaking: boolean) => void,
): boolean {
  const [speaking, setSpeaking] = useState(false);

  useEffect(() => {
    if (!stream || !enabled || stream.getAudioTracks().length === 0) {
      setSpeaking(false);
      onSpeakingChange?.(false);
      return;
    }
    const AudioCtx = window.AudioContext;
    if (!AudioCtx) return;

    let ctx: AudioContext | null = null;
    let timerId = 0;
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
        const active = Math.sqrt(sum / data.length) > 0.035;
        setSpeaking(active);
        onSpeakingChange?.(active);
        timerId = window.setTimeout(sample, 160);
      };
      sample();
    } catch {
      setSpeaking(false);
    }

    return () => {
      if (timerId) window.clearTimeout(timerId);
      if (ctx) void ctx.close().catch(() => {});
    };
  }, [stream, enabled, onSpeakingChange]);

  return speaking;
}

function StageTile({
  participant,
  pinned,
  large = false,
  onTogglePin,
  onSpeaking,
}: {
  participant: MeetStageParticipant;
  pinned: boolean;
  large?: boolean;
  onTogglePin: () => void;
  onSpeaking: (active: boolean) => void;
}) {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const speaking = useLiveSpeaking(participant.stream, participant.hasAudio, onSpeaking);

  useEffect(() => {
    const el = videoRef.current;
    if (!el) return;
    el.srcObject = participant.hasVideo ? participant.stream : null;
    if (participant.hasVideo && participant.stream) {
      void el.play().catch(() => {});
    }
  }, [participant.stream, participant.hasVideo]);

  return (
    <div
      className={`group relative flex items-center justify-center overflow-hidden rounded-lg border bg-surface transition ${
        large ? 'min-h-[42vh] flex-1' : 'aspect-video'
      } ${speaking ? 'border-accent ring-1 ring-accent' : 'border-line'}`}
    >
      {participant.hasVideo ? (
        <video
          ref={videoRef}
          autoPlay
          playsInline
          muted
          className={`h-full w-full object-cover ${participant.isSelf ? '-scale-x-100' : ''}`}
        />
      ) : (
        <div
          className={`flex items-center justify-center rounded-full font-semibold ${
            large ? 'h-20 w-20 text-xl' : 'h-12 w-12 text-sm'
          } ${
            speaking
              ? 'bg-accent-soft text-accent-text ring-1 ring-accent'
              : 'bg-surface-active text-ink'
          }`}
        >
          {participantInitials(participant.label)}
        </div>
      )}

      <button
        type="button"
        onClick={onTogglePin}
        aria-label={pinned ? t('stage.unpin') : t('stage.pin')}
        title={pinned ? t('stage.unpin') : t('stage.pin')}
        className={`absolute top-2 right-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-line-strong bg-dock text-ink-2 backdrop-blur-xs transition hover:text-ink ${
          pinned
            ? 'opacity-100 text-accent-text'
            : 'opacity-0 group-hover:opacity-100 focus:opacity-100'
        }`}
      >
        {pinned ? <PinOff className="h-3.5 w-3.5" /> : <Pin className="h-3.5 w-3.5" />}
      </button>

      <div className="absolute right-2 bottom-2 left-2 flex items-center justify-between gap-2 rounded-md bg-dock px-2.5 py-1 text-xs backdrop-blur-xs">
        <span className="truncate font-medium text-ink">
          {participant.label}
          {participant.isSelf ? ' (You)' : ''}
        </span>
        {participant.hasAudio ? (
          <Mic className={`h-3.5 w-3.5 shrink-0 ${speaking ? 'text-accent-text' : 'text-ink-3'}`} />
        ) : (
          <MicOff className="h-3.5 w-3.5 shrink-0 text-danger-text" />
        )}
      </div>
    </div>
  );
}

/**
 * Cinema-stage Meet gallery and spotlight view for 1–6 Mini-SFU participants.
 * Supports automatic active-speaker promotion and click-to-pin focus.
 */
export function MeetStageGrid({
  mode,
  participants,
  pinnedId,
  onTogglePin,
  onJoinMic,
  onJoinCam,
}: MeetStageGridProps) {
  const [activeSpeakerId, setActiveSpeakerId] = useState<string | null>(null);

  if (participants.length === 0) {
    return (
      <div className="flex h-full w-full flex-col items-center justify-center p-6 text-center">
        <div className="flex h-12 w-12 items-center justify-center rounded-lg border border-white/10 bg-white/5 text-[#B8C8FF]">
          <Users className="h-5 w-5" />
        </div>
        <h2 className="mt-4 text-[15px] font-semibold tracking-tight text-white">
          {t('stage.meetEmptyTitle')}
        </h2>
        <p className="mt-1 max-w-sm text-xs leading-relaxed text-[#9EA6B4]">
          {t('stage.meetEmptyHint')}
        </p>
        <div className="mt-5 flex items-center gap-2">
          {onJoinMic && (
            <button
              type="button"
              onClick={onJoinMic}
              className="ta-primary-shadow inline-flex h-9 items-center gap-1.5 rounded-md bg-accent px-3.5 text-xs font-medium text-accent-ink transition hover:bg-accent-hover"
            >
              <Mic className="h-3.5 w-3.5" />
              Mic On
            </button>
          )}
          {onJoinCam && (
            <button
              type="button"
              onClick={onJoinCam}
              className="ta-control-shadow inline-flex h-9 items-center gap-1.5 rounded-md border border-line-strong bg-surface px-3.5 text-xs font-medium text-ink transition hover:bg-surface-hover"
            >
              <Video className="h-3.5 w-3.5" />
              Cam On
            </button>
          )}
        </div>
      </div>
    );
  }

  const handleSpeaking = (id: string) => (active: boolean) => {
    if (active) {
      setActiveSpeakerId(id);
    }
  };

  if (mode === 'spotlight') {
    const { primary, strip } = resolveSpotlight(participants, pinnedId, activeSpeakerId);
    return (
      <div className="flex h-full w-full flex-col gap-3 p-4 pb-20">
        {primary && (
          <StageTile
            participant={primary}
            pinned={pinnedId === primary.id}
            large
            onTogglePin={() => onTogglePin(primary.id)}
            onSpeaking={handleSpeaking(primary.id)}
          />
        )}
        {strip.length > 0 && (
          <div className="grid shrink-0 grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-5">
            {strip.map((peer) => (
              <StageTile
                key={peer.id}
                participant={peer}
                pinned={pinnedId === peer.id}
                onTogglePin={() => onTogglePin(peer.id)}
                onSpeaking={handleSpeaking(peer.id)}
              />
            ))}
          </div>
        )}
      </div>
    );
  }

  const cols = computeGalleryGridCols(participants.length);
  const gridColsClass =
    cols === 1
      ? 'grid-cols-1 max-w-3xl'
      : cols === 2
        ? 'grid-cols-1 sm:grid-cols-2 max-w-5xl'
        : 'grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 max-w-6xl';

  return (
    <div className="flex h-full w-full items-center justify-center p-4 pb-20">
      <div className={`grid w-full gap-3 ${gridColsClass}`}>
        {participants.map((peer) => (
          <StageTile
            key={peer.id}
            participant={peer}
            pinned={pinnedId === peer.id}
            onTogglePin={() => onTogglePin(peer.id)}
            onSpeaking={handleSpeaking(peer.id)}
          />
        ))}
      </div>
    </div>
  );
}
