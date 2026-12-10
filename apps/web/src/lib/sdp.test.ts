import { describe, expect, test } from 'bun:test';
import { recommendedPlayoutDelaySec, upgradeOfferH264Level } from './sdp';

describe('upgradeOfferH264Level', () => {
  test('upgrades Level 3.1 H.264 profiles to Level 5.2 (34) for 120fps support', () => {
    const sdp = [
      'a=fmtp:102 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f',
      'a=fmtp:106 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=64001f',
      'a=fmtp:108 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=420034',
    ].join('\r\n');
    const upgraded = upgradeOfferH264Level(sdp);
    expect(upgraded).toContain('profile-level-id=42e034');
    expect(upgraded).toContain('profile-level-id=640034');
    expect(upgraded).toContain('profile-level-id=420034');
    expect(upgraded).not.toContain('42e01f');
  });

  test('does not downgrade higher levels', () => {
    const sdp = 'a=fmtp:102 profile-level-id=640034';
    expect(upgradeOfferH264Level(sdp, '32')).toBe(sdp);
  });
});

describe('recommendedPlayoutDelaySec', () => {
  test('avoids 0ms jitter buffer drops on Safari/WKWebView and keeps Chromium ultra-low', () => {
    const webkitUA =
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)';
    const chromeUA =
      'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36';
    expect(recommendedPlayoutDelaySec(webkitUA)).toBe(0.025);
    expect(recommendedPlayoutDelaySec(chromeUA)).toBe(0.012);
  });
});
