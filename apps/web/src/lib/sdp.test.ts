import { describe, expect, test } from 'bun:test';
import {
  prefersZeroPlayoutDelay,
  rankMeetCameraCodecs,
  rankReceiveVideoCodecs,
  recommendedPlayoutDelaySec,
  screenPlayoutDelaySec,
  upgradeOfferH264Level,
  upgradeOfferVideoLevels,
} from './sdp';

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

describe('upgradeOfferVideoLevels', () => {
  test('upgrades both H.264 and H.265 level-id to 4K@120fps headroom without downgrading', () => {
    const sdp = [
      'm=video 9 UDP/TLS/RTP/SAVPF 116 118 112 45',
      'a=rtpmap:116 H265/90000',
      'a=rtpmap:118 H265/90000',
      'a=rtpmap:112 H264/90000',
      'a=rtpmap:45 AV1/90000',
      'a=fmtp:45 level-idx=5;profile=0',
      'a=fmtp:116 level-id=93;profile-id=1;tier-flag=0;tx-mode=SRST',
      'a=fmtp:118 level-id=180;profile-id=2;tier-flag=0;tx-mode=SRST',
      'a=fmtp:112 packetization-mode=1;profile-level-id=64001f',
      'm=video 9 UDP/TLS/RTP/SAVPF 116',
      'a=sendonly',
      'a=rtpmap:116 H265/90000',
      'a=fmtp:116 level-id=93',
    ].join('\r\n');
    const upgraded = upgradeOfferVideoLevels(sdp);
    expect(upgraded).toEndWith('a=fmtp:116 level-id=93');
    expect(upgraded).toContain('level-id=156;profile-id=1');
    expect(upgraded).toContain('level-id=180;profile-id=2');
    expect(upgraded).toContain('profile-level-id=640034');
  });
});

describe('rankReceiveVideoCodecs', () => {
  const sample = [
    { mimeType: 'video/VP8' },
    { mimeType: 'video/H264', sdpFmtpLine: 'profile-level-id=42e034' },
    { mimeType: 'video/H264', sdpFmtpLine: 'profile-level-id=640034' },
    { mimeType: 'video/H265', sdpFmtpLine: 'profile-id=1;tier-flag=0' },
    { mimeType: 'video/H265', sdpFmtpLine: 'profile-id=2;tier-flag=0' },
  ];

  test('prioritizes H265 Main10 when HDR enabled', () => {
    const ranked = rankReceiveVideoCodecs(sample, { preferredCodec: 'auto', hdrEnabled: true });
    expect(ranked[0].sdpFmtpLine).toContain('profile-id=2');
    expect(ranked[1].sdpFmtpLine).toContain('profile-id=1');
    expect(ranked[2].sdpFmtpLine).toContain('640034');
  });

  test('prioritizes H264 High when user selects h264', () => {
    const ranked = rankReceiveVideoCodecs(sample, { preferredCodec: 'h264', hdrEnabled: false });
    expect(ranked[0].sdpFmtpLine).toContain('640034');
    expect(ranked[1].sdpFmtpLine).toContain('42e034');
  });
});

describe('rankMeetCameraCodecs', () => {
  test('prefers H264 Constrained Baseline and VP8 over slow CPU AV1/VP9 or H265', () => {
    const sample = [
      { mimeType: 'video/AV1' },
      { mimeType: 'video/VP9', sdpFmtpLine: 'profile-id=0' },
      { mimeType: 'video/H265', sdpFmtpLine: 'profile-id=1' },
      { mimeType: 'video/VP8' },
      { mimeType: 'video/H264', sdpFmtpLine: 'packetization-mode=1;profile-level-id=42e01f' },
      { mimeType: 'video/rtx', sdpFmtpLine: 'apt=96' },
    ];
    const ranked = rankMeetCameraCodecs(sample);
    expect(ranked[0].mimeType).toBe('video/H264');
    expect(ranked[1].mimeType).toBe('video/VP8');
    expect(ranked[ranked.length - 1].mimeType).toBe('video/rtx');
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

describe('zero playout delay for shared screens', () => {
  const chrome =
    'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36';
  const edge = `${chrome} Edg/134.0.0.0`;
  const headless = chrome.replace('Chrome/', 'HeadlessChrome/');
  const safari =
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15';
  const firefox = 'Mozilla/5.0 (X11; Linux x86_64; rv:135.0) Gecko/20100101 Firefox/135.0';

  test('only Chromium asks for it', () => {
    for (const ua of [chrome, edge, headless]) expect(prefersZeroPlayoutDelay(ua)).toBe(true);
    for (const ua of [safari, firefox, '']) expect(prefersZeroPlayoutDelay(ua)).toBe(false);
  });

  test('a screen buffer minimum would keep Chromium from showing frames at once', () => {
    expect(screenPlayoutDelaySec(chrome)).toBe(0);
    expect(screenPlayoutDelaySec(safari)).toBe(0.025);
    expect(screenPlayoutDelaySec(firefox)).toBe(0.012);
  });
});
