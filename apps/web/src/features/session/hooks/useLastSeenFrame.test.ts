import { describe, expect, test } from 'bun:test';
import { canSaveLastSeenFrame } from './useLastSeenFrame';

const remote = {
  hostName: 'Studio Mac',
  viewer: true,
  directRemote: true,
  sharerId: 'p_host',
  sharingLocally: false,
  showingScreen: true,
  privacy: false,
  ready: true,
};

describe('last-seen screen eligibility', () => {
  test('a viewer can save the host screen without a control grant', () => {
    expect(canSaveLastSeenFrame(remote)).toBe(true);
  });
  test('never saves a host preview, local share, meeting, or another presenter', () => {
    for (const change of [
      { viewer: false },
      { sharingLocally: true },
      { directRemote: false },
      { sharerId: 'p_peer' },
      { sharerId: '' },
    ]) {
      expect(canSaveLastSeenFrame({ ...remote, ...change })).toBe(false);
    }
  });
  test('never saves hidden, private, unidentified or unready screens', () => {
    for (const change of [
      { showingScreen: false },
      { privacy: true },
      { hostName: ' ' },
      { ready: false },
    ]) {
      expect(canSaveLastSeenFrame({ ...remote, ...change })).toBe(false);
    }
  });
});
