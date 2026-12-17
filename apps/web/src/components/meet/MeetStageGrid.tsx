import { Mic, MicOff, MonitorUp, Pin, PinOff, Users, Video } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { useSpeakingIndicator } from '../../lib/audio/speakingMonitor';
import { t } from '../../lib/i18n';
import { participantInitials } from '../../lib/meet';
import {
  computeGalleryGridCols,
  type MeetStageParticipant,
  resolveSpotlight,
} from '../../lib/meetLayout';
import { Button } from '../ui/Button';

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
  onActiveSpeaker,
}: {
  participant: MeetStageParticipant;
  pinned: boolean;
  large?: boolean;
  onTogglePin: () => void;
  onActiveSpeaker: (id: string) => void;
}) {
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const handleSpeaking = useCallback(
    (active: boolean) => {
      if (active) onActiveSpeaker(participant.id);
    },
    [onActiveSpeaker, participant.id],
  );
  const speaking = useSpeakingIndicator(participant.stream, participant.hasAudio, handleSpeaking);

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
      className={`group relative flex min-w-0 items-center justify-center overflow-hidden rounded-media bg-surface ${large ? 'min-h-0 flex-1' : 'aspect-video min-h-0 max-h-full w-full'} ${speaking ? 'ring-2 ring-accent' : participant.isSharing ? 'ring-2 ring-live' : ''}`}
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
            className={`flex items-center justify-center rounded-full font-display font-bold transition-colors duration-150 ease-out ${
              large ? 'h-24 w-24 text-2xl' : 'h-16 w-16 text-lg'
            } ${speaking ? 'bg-accent text-accent-ink' : 'bg-accent-soft text-accent-text'}`}
          >
            {participantInitials(participant.label)}
          </div>
        </div>
      )}

      {participant.isSharing && (
        <span className="ta-chip-glass absolute top-3 left-3 inline-flex max-w-[calc(100%-5rem)] items-center gap-2 rounded-full px-3 py-2 text-[13px]">
          <MonitorUp size={16} />
          <span className="truncate" title={t('call.presenting')}>
            {t('call.presenting')}
          </span>
        </span>
      )}
      <Button
        data-touch-ui
        data-chrome
        iconOnly
        onClick={onTogglePin}
        aria-pressed={pinned}
        title={t(pinned ? 'stage.unpin' : 'stage.pin')}
        aria-label={t(pinned ? 'stage.unpin' : 'stage.pin')}
        className={`absolute top-3 right-3 ${pinned ? 'bg-accent-soft! text-accent-text!' : 'opacity-0 group-hover:opacity-100 focus:opacity-100 pointer-coarse:opacity-100'}`}
      >
        {pinned ? <PinOff size={18} /> : <Pin size={18} />}
      </Button>
      <div className="ta-chip-glass absolute bottom-3 left-3 flex max-w-[calc(100%-1.5rem)] items-center gap-2 rounded-full px-3 py-2 text-sm font-medium">
        {participant.hasAudio ? (
          <Mic size={16} className="shrink-0" />
        ) : (
          <MicOff size={16} className="shrink-0" />
        )}
        <span className="truncate" title={participant.label}>
          {participant.label}
          {participant.isSelf ? ` (${t('call.you')})` : ''}
        </span>
        {participant.isHost && <span className="shrink-0 text-[13px]">· {t('call.host')}</span>}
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
  const handleActiveSpeaker = useCallback((id: string) => {
    setActiveSpeakerId(id);
  }, []);

  if (participants.length === 0) {
    return (
      <div className="mx-4 flex max-w-sm flex-col items-center gap-3 rounded-card bg-surface p-6 text-center">
        <Users size={20} className="text-accent-text" />
        <h2 className="font-display text-xl font-bold">{t('stage.meetEmptyTitle')}</h2>
        <p className="text-sm text-ink-2">{t('stage.meetEmptyHint')}</p>
        <div className="flex flex-wrap justify-center gap-2">
          {onJoinMic && (
            <Button variant="primary" icon={<Mic size={16} />} onClick={onJoinMic}>
              {t('call.unmute')}
            </Button>
          )}
          {onJoinCam && (
            <Button icon={<Video size={16} />} onClick={onJoinCam}>
              {t('call.camOn')}
            </Button>
          )}
        </div>
      </div>
    );
  }

  if (mode === 'spotlight') {
    const { primary, strip } = resolveSpotlight(participants, pinnedId, activeSpeakerId);
    return (
      <div className="flex h-full min-h-0 w-full flex-col gap-3 overflow-hidden px-4 pt-20 pb-[var(--dock-clearance)]">
        {primary && (
          <StageTile
            participant={primary}
            pinned={pinnedId === primary.id}
            large
            onTogglePin={() => onTogglePin(primary.id)}
            onActiveSpeaker={handleActiveSpeaker}
          />
        )}
        {strip.length > 0 && (
          <div className="grid max-h-[38%] shrink-0 grid-cols-[repeat(auto-fit,minmax(min(100%,17rem),1fr))] justify-items-center gap-2.5 overflow-y-auto p-1 [&>*]:max-w-72">
            {strip.map((peer) => (
              <StageTile
                key={peer.id}
                participant={peer}
                pinned={pinnedId === peer.id}
                onTogglePin={() => onTogglePin(peer.id)}
                onActiveSpeaker={handleActiveSpeaker}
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
    <div className="flex h-full min-h-0 w-full items-center-safe justify-center overflow-y-auto px-4 pt-20 pb-[var(--dock-clearance)]">
      <div className={`grid w-full gap-3 ${gridColsClass}`}>
        {participants.map((peer) => (
          <StageTile
            key={peer.id}
            participant={peer}
            pinned={pinnedId === peer.id}
            onTogglePin={() => onTogglePin(peer.id)}
            onActiveSpeaker={handleActiveSpeaker}
          />
        ))}
      </div>
    </div>
  );
}
