import { expect, test } from 'bun:test';
import type { PeerQualityStats } from '@tailconnect/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { StatsHud } from '../components/hud/StatsHud';
import { buildDiagnosticsReport } from './diagnostics';
import { sampleStreamStats } from './rtcStats';
import { peerMetrics, sessionSample } from './sessionDiagnostics';
import type { WebRTCSessionSnapshot } from './webrtc';

const camera = {
  type: 'inbound-rtp',
  kind: 'video',
  id: 'cam',
  trackIdentifier: 'webcam',
  frameWidth: 640,
  framesDecoded: 260,
};
const screen = {
  type: 'inbound-rtp',
  kind: 'video',
  id: 'screen-id',
  trackIdentifier: 'desk',
  frameWidth: 2560,
  frameHeight: 1440,
  packetsReceived: 250,
  packetsLost: 20,
  framesDecoded: 45,
};
const sent = {
  type: 'outbound-rtp',
  kind: 'video',
  frameWidth: 1920,
  frameHeight: 1080,
  framesEncoded: 130,
  bytesSent: 20000,
};
function report(...stats: object[]) {
  return stats as unknown as RTCStatsReport;
}

test('measures the active screen and outgoing video independently of arriving webcam tracks', () => {
  const first = sampleStreamStats(report(camera, screen, sent), null, 'desk');
  expect(first.width).toBe(2560);
  expect(first.sent?.width).toBe(1920);
  const next = sampleStreamStats(
    report({ ...screen, packetsReceived: 349, packetsLost: 21 }, camera, {
      ...sent,
      bytesSent: 22000,
      framesEncoded: 160,
    }),
    { ...first, timestamp: performance.now() - 1000 },
    'desk',
  );
  expect(next.packetLossPct).toBeCloseTo(1);
  expect(next.sent?.fps).toBeCloseTo(30, 0);
  expect(next.sent?.bitrateKbps).toBeCloseTo(16, 0);
  expect(sampleStreamStats(report(camera), next, 'desk').width).toBe(0);
  expect(sampleStreamStats(report({ ...camera, framesDecoded: 3000 }), next, 'webcam').fps).toBe(0);
});
test('records relay if either side uses it and takes RTT from the selected pair', () => {
  const sample = sampleStreamStats(
    report(
      { type: 'transport', selectedCandidatePairId: 'used' },
      { type: 'candidate-pair', id: 'unused', nominated: true, currentRoundTripTime: 1 },
      {
        type: 'candidate-pair',
        id: 'used',
        remoteCandidateId: 'relay',
        currentRoundTripTime: 0.06,
      },
      { type: 'remote-candidate', id: 'relay', candidateType: 'relay' },
    ),
    null,
  );
  expect(sample.relay).toBeTrue();
  expect(sample.rttMs).toBeCloseTo(60);
});
test('AI copy is available before a video connection exists', () => {
  const html = renderToStaticMarkup(createElement(StatsHud, { visible: true }));
  expect(html).toContain('Copy diagnostics for AI');
  expect(html).toContain('Connection diagnostics');
});
test('both parties export only technical observations, never identities, host payloads, or media device ids', () => {
  const peer = {
    peer_id: 'secret-name',
    ice_state: 'connected',
    candidate_type: 'relay',
    rtt_ms: 32,
    quality_profile: '1080p_30',
    target_fps: 30,
    quality_override: 'ultra',
    quality_bounded: true,
    active_codec: 'secret-name',
    error: 'secret-name',
    last_input_error: 'http://secret-name',
    bitrate_kbps: 5100,
  } as unknown as PeerQualityStats;
  for (const isHost of [true, false]) {
    const sample = sessionSample({
      isHost,
      snapshot: { connectionState: 'connected', error: 'secret-name' } as WebRTCSessionSnapshot,
      peers: [peer],
      mic: false,
      camera: true,
      sharing: true,
      viewing: false,
      audioMuted: false,
      localShare: {
        active: true,
        frames_sent: 5,
        input_ready: false,
        capture_ready: true,
        quality_error: 'secret-name',
        quality_adaptive: false,
      },
      cameraSize: { deviceId: 'secret-name', width: 1920 },
    });
    const text = buildDiagnosticsReport({
      connectionState: 'connected',
      iceState: 'completed',
      userAgent: 'Chrome/146.0.0.0',
      samples: [sample],
      stats: sampleStreamStats(report(screen), null),
    });
    expect(text).not.toContain('secret-name');
    expect(text).not.toContain('screen-id');
    expect(text).not.toContain('URL:');
    expect(text).toContain('"targetFps":30');
    expect(text).toContain('"bounded":true');
    expect(text).toContain('"changeFailed":true');
    expect(text).toContain('"adaptive":false');
    expect(text).toContain(isHost ? '"role":"host"' : '"role":"viewer"');
  }
});

test('peerMetrics emits only allowlisted technical metric keys', () => {
  const peer = {
    peer_id: 'p_secret',
    ice_state: 'connected',
    candidate_type: 'host',
    rtt_ms: 12,
    packet_loss_ratio: 0.01,
    bitrate_kbps: 2400,
    relayed_via_derp: false,
    quality_profile: '1080p_30',
    quality_override: 'high',
    quality_bounded: false,
    target_fps: 30,
    active_codec: 'h264',
    active_hdr: false,
    open_channels: 2,
    unexpected_identity: 'should-not-leak',
  } as unknown as PeerQualityStats;

  expect(Object.keys(peerMetrics(peer)).sort()).toEqual([
    'bounded',
    'candidate',
    'channels',
    'codec',
    'hdr',
    'ice',
    'kbps',
    'lossRatio',
    'override',
    'profile',
    'relayed',
    'rttMs',
    'targetFps',
  ]);
});
