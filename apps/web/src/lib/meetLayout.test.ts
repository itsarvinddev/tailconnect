import { describe, expect, test } from 'bun:test';
import { computeGalleryGridCols, type MeetStageParticipant, resolveSpotlight } from './meetLayout';

const makePeer = (
  id: string,
  overrides: Partial<MeetStageParticipant> = {},
): MeetStageParticipant => ({
  id,
  label: id,
  stream: null,
  hasVideo: false,
  hasAudio: true,
  isSelf: false,
  ...overrides,
});

describe('Meet gallery grid & spotlight layout helpers', () => {
  test('chooses optimal grid columns for 1 to 6 participants', () => {
    expect(computeGalleryGridCols(0)).toBe(1);
    expect(computeGalleryGridCols(1)).toBe(1);
    expect(computeGalleryGridCols(2)).toBe(2);
    expect(computeGalleryGridCols(4)).toBe(2);
    expect(computeGalleryGridCols(5)).toBe(3);
    expect(computeGalleryGridCols(6)).toBe(3);
  });

  test('prioritizes explicit pin, then active speaker, then remote video peer', () => {
    const self = makePeer('self', { isSelf: true, hasVideo: true });
    const audioPeer = makePeer('p1', { hasVideo: false });
    const videoPeer = makePeer('p2', { hasVideo: true });
    const list = [self, audioPeer, videoPeer];

    // No pin, no active speaker -> prefers remote peer with video.
    const defaultPick = resolveSpotlight(list, null, null);
    expect(defaultPick.primary?.id).toBe('p2');
    expect(defaultPick.strip.map((p) => p.id)).toEqual(['self', 'p1']);

    // Active speaker overrides default video preference.
    const speakerPick = resolveSpotlight(list, null, 'p1');
    expect(speakerPick.primary?.id).toBe('p1');
    expect(speakerPick.strip.map((p) => p.id)).toEqual(['self', 'p2']);

    // Explicit pin wins over active speaker.
    const pinnedPick = resolveSpotlight(list, 'self', 'p1');
    expect(pinnedPick.primary?.id).toBe('self');
    expect(pinnedPick.strip.map((p) => p.id)).toEqual(['p1', 'p2']);

    // Stale pin ID gracefully falls back.
    const stalePin = resolveSpotlight(list, 'p_gone', null);
    expect(stalePin.primary?.id).toBe('p2');
  });

  test('handles empty participant list safely', () => {
    expect(resolveSpotlight([], null, null)).toEqual({ primary: null, strip: [] });
  });
});
