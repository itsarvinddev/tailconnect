import { Mic, MicOff, MonitorUp, Pin, PinOff, Users, Video } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { useSpeakingIndicator } from '../../lib/audio/speakingMonitor';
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
  const speaking = useSpeakingIndicator(participant.stream, participant.hasAudio, onSpeaking);

  useEffect(() => {
    const el = videoRef.current;
    if (!el) return;
    if (participant.hasVideo && participant.stream) {
      el.srcObject = participant.stream;
      void el.play().catch(() => {});
    } else {
      el.pause();
      el.srcObject = null;
    }
    return () => {
      el.pause();
      el.srcObject = null;
    };
  }, [participant.stream, participant.hasVideo]);

  return (
    <div
      className={`group relative flex items-center justify-center overflow-hidden rounded-xl border bg-surface transition ${
        large ? 'min-h-0 flex-1' : 'aspect-video min-h-0 max-h-full w-full'
      } ${
        speaking
          ? 'border-accent ring-2 ring-accent/70'
          : participant.isSharing
            ? 'border-live/60 ring-1 ring-live/40'
            : 'border-line-strong'
      }`}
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
        <div className="flex flex-col items-center justify-center gap-3 p-4">
          <div
            className={`flex items-center justify-center rounded-full font-semibold tracking-wide transition ${
              large ? 'h-24 w-24 text-2xl' : 'h-16 w-16 text-lg'
            } ${
              speaking
                ? 'bg-accent text-accent-ink ring-4 ring-accent/35'
                : 'border border-line-strong bg-surface-active text-ink'
            }`}
          >
            {participantInitials(participant.label)}
          </div>
        </div>
      )}

      {participant.isSharing && (
        <span className="absolute top-2.5 left-2.5 inline-flex items-center gap-1 rounded-full border border-live/40 bg-dock px-2 py-0.5 text-[10.5px] font-medium text-live-text backdrop-blur-xs">
          <MonitorUp className="h-3 w-3" />
          Sharing
        </span>
      )}

      <button
        type="button"
        onClick={onTogglePin}
        aria-label={pinned ? t('stage.unpin') : t('stage.pin')}
        title={pinned ? t('stage.unpin') : t('stage.pin')}
        className={`absolute top-2.5 right-2.5 inline-flex h-7 w-7 items-center justify-center rounded-md border border-line-strong bg-dock text-ink-2 backdrop-blur-xs transition hover:text-ink ${
          pinned
            ? 'opacity-100 text-accent-text'
            : 'opacity-0 group-hover:opacity-100 focus:opacity-100'
        }`}
      >
        {pinned ? <PinOff className="h-3.5 w-3.5" /> : <Pin className="h-3.5 w-3.5" />}
      </button>

      <div className="absolute right-2.5 bottom-2.5 left-2.5 flex items-center justify-between gap-2 rounded-lg bg-dock px-2.5 py-1.5 text-xs backdrop-blur-xs">
        <span className="flex min-w-0 items-center gap-1.5 truncate font-medium text-ink">
          <span className="truncate">
            {participant.label}
            {participant.isSelf ? ' (You)' : ''}
          </span>
          {participant.isHost && (
            <span className="shrink-0 rounded border border-line-strong bg-surface px-1.5 py-0.2 text-[9.5px] font-medium text-ink-2">
              Host
            </span>
          )}
        </span>
        {participant.hasAudio ? (
          <Mic
            className={`h-3.5 w-3.5 shrink-0 ${speaking ? 'text-accent-text' : 'text-live-text'}`}
          />
        ) : (
          <MicOff className="h-3.5 w-3.5 shrink-0 text-ink-3" />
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
      <div className="flex h-full min-h-0 w-full flex-col gap-3 overflow-hidden p-4 pb-20">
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
    <div className="flex h-full min-h-0 w-full items-center justify-center overflow-y-auto p-4 pb-20">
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
