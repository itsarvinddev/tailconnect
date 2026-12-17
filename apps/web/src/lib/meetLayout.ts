export type StageViewMode = 'screen' | 'grid' | 'spotlight';

export interface MeetStageParticipant {
  id: string;
  label: string;
  stream: MediaStream | null;
  hasVideo: boolean;
  hasAudio: boolean;
  isSelf?: boolean;
  isHost?: boolean;
  isSharing?: boolean;
}

export interface SpotlightResolution {
  primary: MeetStageParticipant | null;
  strip: MeetStageParticipant[];
}

export function computeGalleryGridCols(count: number): 1 | 2 | 3 {
  if (count <= 1) return 1;
  if (count <= 4) return 2;
  return 3;
}

export function resolveSpotlight(
  participants: readonly MeetStageParticipant[],
  pinnedId: string | null,
  activeSpeakerId: string | null,
): SpotlightResolution {
  if (participants.length === 0) {
    return { primary: null, strip: [] };
  }

  let primary: MeetStageParticipant | undefined;

  if (pinnedId) {
    primary = participants.find((p) => p.id === pinnedId);
  }
  if (!primary && activeSpeakerId) {
    primary = participants.find((p) => p.id === activeSpeakerId);
  }
  if (!primary) {
    primary =
      participants.find((p) => !p.isSelf && p.hasVideo) ??
      participants.find((p) => !p.isSelf) ??
      participants[0];
  }

  const strip = participants.filter((p) => p.id !== primary.id);
  return { primary, strip };
}
