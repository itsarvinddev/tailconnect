import type { MeetParticipant } from '@tailassist/protocol';

const MEET_STREAM_PREFIX = 'meet-';
const SCREEN_STREAM_PREFIX = 'screen-';

/**
 * Extracts the publishing participant ID from a HostMiniSFU forwarded stream ID
 * (`meet-<peerID>`). Returns null for screen streams.
 */
export function parseMeetStreamPeerId(streamId: string | undefined | null): string | null {
  if (!streamId?.startsWith(MEET_STREAM_PREFIX)) {
    return null;
  }
  const peerId = streamId.slice(MEET_STREAM_PREFIX.length).trim();
  return peerId.length > 0 ? peerId : null;
}

/**
 * Extracts the owning participant ID from a HostMiniSFU forwarded screen-share
 * stream ID (`screen-<peerID>`).
 */
export function parseScreenStreamPeerId(streamId: string | undefined | null): string | null {
  if (!streamId?.startsWith(SCREEN_STREAM_PREFIX)) {
    return null;
  }
  const peerId = streamId.slice(SCREEN_STREAM_PREFIX.length).trim();
  return peerId.length > 0 ? peerId : null;
}

/**
 * Resolves a human-friendly display label for a Meet participant tile using the
 * room participant directory from `GET /api/rooms/{id}/meet`.
 */
export function resolveParticipantLabel(peerId: string, participants?: MeetParticipant[]): string {
  const match = participants?.find((p) => p.id === peerId);
  if (match?.display_name) {
    return match.display_name;
  }
  if (peerId === 'p_host_meet' || peerId === 'p_host') {
    return 'Host';
  }
  return peerId;
}

/**
 * Computes two-letter avatar initials from a participant display name.
 */
export function participantInitials(name: string): string {
  const cleaned = name.replace(/\(.*?\)/g, '').trim();
  if (!cleaned || cleaned === 'TailConnect') return 'TC';
  const parts = cleaned.split(/\s+/).filter(Boolean);
  if (parts.length === 1) {
    return parts[0].slice(0, 2).toUpperCase();
  }
  return `${parts[0][0] ?? ''}${parts[parts.length - 1][0] ?? ''}`.toUpperCase();
}
