import { describe, expect, test } from 'bun:test';
import type { LatencyProbe } from '@tailassist/protocol';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { LatencyStages } from '../components/hud/StatsHud';
import { buildDiagnosticsReport } from './diagnostics';
import {
  ClockSync,
  hostFramesFromProbe,
  joinFrame,
  LatencyTracker,
  latencyReportLines,
  percentile,
  startFrameSampler,
  viewerFrameFromMetadata,
} from './latency';

// The host's clock runs this far ahead of the viewer's in every scenario.
const OFFSET = 1_797_400_000_000;

describe('ClockSync', () => {
  test('recovers the offset from a symmetric exchange', () => {
    const clock = new ClockSync();
    // Sent at 1000, 4 ms each way, answered at host time 1004 + OFFSET.
    clock.add(1000, 1004 + OFFSET, 1008);
    expect(clock.best()).toEqual({ offsetMs: OFFSET, uncertaintyMs: 4 });
  });

  test('trusts the shortest round trip, not the latest', () => {
    const clock = new ClockSync();
    clock.add(1000, 1002 + OFFSET, 1004);
    // This reply waited 60 ms behind a file transfer on the way back.
    clock.add(2000, 2002 + OFFSET, 2064);
    expect(clock.best()).toEqual({ offsetMs: OFFSET, uncertaintyMs: 2 });
  });

  test('forgets old exchanges and rejects impossible ones', () => {
    const clock = new ClockSync();
    clock.add(1000, 1001 + OFFSET, 1002);
    clock.add(40_000, 40_010 + OFFSET + 7, 40_020);
    expect(clock.best()).toEqual({ offsetMs: OFFSET + 7, uncertaintyMs: 10 });

    const empty = new ClockSync();
    empty.add(1000, 1000 + OFFSET, 990); // answered before it was sent
    empty.add(1000, 1000 + OFFSET, 9000); // a stalled channel, not a measurement
    empty.add(Number.NaN, OFFSET, 1000);
    expect(empty.best()).toBeNull();
  });
});

describe('hostFramesFromProbe', () => {
  test('places each frame on the host clock', () => {
    const frames = hostFramesFromProbe({
      client_sent_ms: 0,
      host_ms: OFFSET + 5000,
      rtp: [90_000, 91_500],
      age_us: [40_000, 24_000],
      send_us: [350, 90],
      encode_us: [9300, 0],
      bytes: [18_000, 2100],
      key: [true, false],
    });
    expect(frames).toEqual([
      {
        rtp: 90_000,
        readHostMs: OFFSET + 4960,
        sendMs: 0.35,
        encodeMs: 9.3,
        bytes: 18_000,
        key: true,
      },
      {
        rtp: 91_500,
        readHostMs: OFFSET + 4976,
        sendMs: 0.09,
        encodeMs: null,
        bytes: 2100,
        key: false,
      },
    ]);
  });

  test('ignores a malformed reply instead of inventing frames', () => {
    expect(hostFramesFromProbe({ client_sent_ms: 0 })).toEqual([]);
    expect(hostFramesFromProbe({ client_sent_ms: 0, host_ms: 5, rtp: [1], age_us: [] })).toEqual(
      [],
    );
    const junk = { client_sent_ms: 0, host_ms: 5, rtp: [1, 2], age_us: [-4, 'x'], send_us: [1, 1] };
    expect(hostFramesFromProbe(junk as unknown as LatencyProbe)).toEqual([]);
  });
});

describe('viewerFrameFromMetadata', () => {
  test('reads a WebRTC frame and converts the decoder time from seconds', () => {
    expect(
      viewerFrameFromMetadata({
        rtpTimestamp: 90_000,
        receiveTime: 5010,
        presentationTime: 5030,
        expectedDisplayTime: 5038,
        processingDuration: 0.004,
      }),
    ).toEqual({ rtp: 90_000, receiveMs: 5010, presentMs: 5030, displayMs: 5038, decodeMs: 4 });
  });

  test('declines a frame the browser did not identify or time', () => {
    // A local file or a browser without WebRTC frame metadata.
    expect(
      viewerFrameFromMetadata({ presentationTime: 5030, expectedDisplayTime: 5038 }),
    ).toBeNull();
    expect(
      viewerFrameFromMetadata({ rtpTimestamp: 1, receiveTime: 5040, presentationTime: 5030 }),
    ).toBeNull();
  });

  test('works without the optional fields', () => {
    expect(
      viewerFrameFromMetadata({
        rtpTimestamp: 4_294_967_295,
        receiveTime: 10,
        presentationTime: 30,
      }),
    ).toEqual({ rtp: 4_294_967_295, receiveMs: 10, presentMs: 30, displayMs: 30, decodeMs: null });
  });
});

// One frame through the whole pipeline, in viewer-clock milliseconds:
// read by the host at 5000, sent 0.4 ms later, 6 ms on the wire, 14 ms in the
// jitter buffer, 4 ms decoding, 8 ms waiting for the display.
const host = {
  rtp: 90_000,
  readHostMs: OFFSET + 5000,
  sendMs: 0.4,
  encodeMs: 9.6,
  bytes: 4000,
  key: false,
};
const viewer = {
  rtp: 90_000,
  receiveMs: 5006.4,
  presentMs: 5024.4,
  displayMs: 5032.4,
  decodeMs: 4,
};

describe('joinFrame', () => {
  test('splits a frame into stages that add up to the total', () => {
    const s = joinFrame(host, viewer, OFFSET);
    expect(s.encode).toBeCloseTo(9.6, 3);
    expect(s.host).toBeCloseTo(0.4, 3);
    expect(s.network).toBeCloseTo(6, 3);
    expect(s.buffer).toBeCloseTo(14, 3);
    expect(s.decode).toBeCloseTo(4, 3);
    expect(s.display).toBeCloseTo(8, 3);
    expect(s.total).toBeCloseTo(42, 3);
    expect(s.total).toBeCloseTo(
      (s.encode ?? 0) + s.host + s.network + s.buffer + (s.decode ?? 0) + s.display,
      6,
    );
  });

  test('keeps the total honest when a side cannot report a stage', () => {
    const s = joinFrame({ ...host, encodeMs: null }, { ...viewer, decodeMs: null }, OFFSET);
    expect(s.encode).toBeNull();
    expect(s.decode).toBeNull();
    // Decoding is still inside the time the browser held the frame.
    expect(s.buffer).toBeCloseTo(18, 3);
    expect(s.total).toBeCloseTo(32.4, 3);
  });

  test('never reports a negative network time from clock error', () => {
    // A 3 ms clock error on a 1 ms link would put arrival before departure.
    const s = joinFrame(host, { ...viewer, receiveMs: 5001.4 }, OFFSET - 3);
    expect(s.network).toBe(0);
  });
});

describe('percentile', () => {
  test('uses the nearest rank', () => {
    const values = [5, 1, 4, 2, 3];
    expect(percentile(values, 50)).toBe(3);
    expect(percentile(values, 95)).toBe(5);
    expect(percentile([7], 95)).toBe(7);
    expect(percentile([], 50)).toBeNull();
    expect(values).toEqual([5, 1, 4, 2, 3]);
  });
});

function probe(
  frames: { rtp: number; readMs: number; key?: boolean; encodeUs?: number }[],
  hostNow: number,
  sent: number,
) {
  return {
    client_sent_ms: sent,
    host_ms: hostNow + OFFSET,
    native: true,
    next: 7,
    rtp: frames.map((f) => f.rtp),
    age_us: frames.map((f) => Math.round((hostNow - f.readMs) * 1000)),
    send_us: frames.map(() => 400),
    encode_us: frames.map((f) => f.encodeUs ?? 9600),
    bytes: frames.map(() => 4000),
    key: frames.map((f) => f.key === true),
  } satisfies LatencyProbe;
}

function presented(rtp: number, readMs: number, extraBufferMs = 0) {
  const receiveMs = readMs + 0.4 + 6;
  const presentMs = receiveMs + 18 + extraBufferMs;
  return { rtp, receiveMs, presentMs, displayMs: presentMs + 8, decodeMs: 4 };
}

describe('LatencyTracker', () => {
  test('joins frames whichever side reports first', () => {
    const tracker = new LatencyTracker();
    // Frame A was presented before the host's report arrived; frame B after.
    tracker.addViewerFrame(presented(1000, 5000));
    tracker.addProbeReply(
      probe(
        [
          { rtp: 1000, readMs: 5000 },
          { rtp: 2500, readMs: 5016 },
        ],
        5052,
        5050,
      ),
      5054,
    );
    expect(tracker.next).toBe(7);
    expect(tracker.summary(5060).frames).toBe(1);
    tracker.addViewerFrame(presented(2500, 5016));

    const summary = tracker.summary(5100);
    expect(summary.frames).toBe(2);
    expect(summary.source).toBe('native');
    expect(summary.viewerTimings).toBe(true);
    expect(summary.clockUncertaintyMs).toBe(2);
    expect(summary.stages.network?.p50).toBeCloseTo(6, 3);
    expect(summary.stages.encode?.p50).toBeCloseTo(9.6, 3);
    expect(summary.stages.total?.p50).toBeCloseTo(42, 3);
  });

  test('reports the median and the tail separately, and keyframes on their own', () => {
    const tracker = new LatencyTracker();
    const frames = Array.from({ length: 20 }, (_, i) => ({
      rtp: 1000 + i * 1500,
      readMs: 5000 + i * 16,
      key: i === 19,
    }));
    tracker.addProbeReply(probe(frames, 5400, 5398), 5402);
    // The keyframe waits 40 ms longer; one frame in twenty is past the 95th percentile.
    for (const [i, f] of frames.entries())
      tracker.addViewerFrame(presented(f.rtp, f.readMs, i === 19 ? 40 : 0));

    const summary = tracker.summary(5500);
    expect(summary.frames).toBe(20);
    expect(summary.stages.buffer?.p50).toBeCloseTo(14, 3);
    expect(summary.stages.buffer?.p95).toBeCloseTo(14, 3);
    expect(summary.stages.total?.p50).toBeCloseTo(42, 3);
    expect(summary.keyframes).toBe(1);
    expect(summary.keyframeTotalMs).toBeCloseTo(82, 3);
  });

  test('still reports the host stages when the browser cannot time frames', () => {
    const tracker = new LatencyTracker();
    tracker.addProbeReply(probe([{ rtp: 1000, readMs: 5000 }], 5052, 5050), 5054);
    const summary = tracker.summary(5100);
    expect(summary.frames).toBe(0);
    expect(summary.viewerTimings).toBe(false);
    expect(summary.stages.host?.p50).toBeCloseTo(0.4, 3);
    expect(summary.stages.encode?.p50).toBeCloseTo(9.6, 3);
    expect(summary.stages.network).toBeNull();
    expect(summary.stages.total).toBeNull();
  });

  test('says so when the encoder time is unknown or the source is relayed', () => {
    const noEncode = new LatencyTracker();
    noEncode.addProbeReply(probe([{ rtp: 1000, readMs: 5000, encodeUs: 0 }], 5052, 5050), 5054);
    noEncode.addViewerFrame(presented(1000, 5000));
    const summary = noEncode.summary(5100);
    expect(summary.stages.encode).toBeNull();
    expect(summary.stages.total?.p50).toBeCloseTo(32.4, 3);
    expect(latencyReportLines(summary)).toContain('LatencyNote: total starts at encoder output');

    const relayed = new LatencyTracker();
    relayed.addProbeReply({ client_sent_ms: 5050, host_ms: 5052 + OFFSET }, 5054);
    expect(relayed.summary(5100).source).toBe('relayed');
    expect(relayed.summary(5100).clockUncertaintyMs).toBe(2);
  });

  test('drops measurements older than the window and bounds unmatched frames', () => {
    const tracker = new LatencyTracker();
    tracker.addProbeReply(probe([{ rtp: 1000, readMs: 5000 }], 5052, 5050), 5054);
    tracker.addViewerFrame(presented(1000, 5000));
    expect(tracker.summary(5100).frames).toBe(1);
    const later = tracker.summary(5100 + 6000);
    expect(later.frames).toBe(0);
    expect(later.stages.host).toBeNull();

    // A browser tab that keeps presenting frames the host never describes.
    for (let i = 0; i < 5000; i++) tracker.addViewerFrame(presented(i, 20_000 + i));
    const pending = (tracker as unknown as { viewer: Map<number, unknown> }).viewer;
    expect(pending.size).toBe(600);
  });
});

describe('startFrameSampler', () => {
  test('reports each presented frame until stopped', () => {
    let pending: ((now: number, metadata: object) => void) | null = null;
    const cancelled: number[] = [];
    const video = {
      requestVideoFrameCallback(cb: (now: number, metadata: object) => void) {
        pending = cb;
        return 41;
      },
      cancelVideoFrameCallback(handle: number) {
        cancelled.push(handle);
      },
    };
    const seen: number[] = [];
    const stop = startFrameSampler(video, (frame) => seen.push(frame.rtp));
    const fire = (metadata: object) => {
      const cb = pending;
      pending = null;
      cb?.(0, metadata);
    };
    const present = (rtp: number) =>
      fire({ rtpTimestamp: rtp, receiveTime: 1, presentationTime: 2 });
    present(10);
    present(20);
    // A frame without WebRTC timing keeps the loop alive but is not reported.
    fire({ presentationTime: 3 });
    present(30);
    expect(seen).toEqual([10, 20, 30]);
    stop?.();
    expect(cancelled).toEqual([41]);
    present(40);
    expect(seen).toEqual([10, 20, 30]);
    expect(pending).toBeNull();
  });

  test('returns null where the browser has no frame callback', () => {
    expect(startFrameSampler({}, () => {})).toBeNull();
  });
});

describe('latencyReportLines', () => {
  test('writes timings only', () => {
    const tracker = new LatencyTracker();
    tracker.addProbeReply(probe([{ rtp: 1000, readMs: 5000, key: true }], 5052, 5050), 5054);
    tracker.addViewerFrame(presented(1000, 5000));
    const lines = latencyReportLines(tracker.summary(5100));
    expect(lines).toEqual([
      'LatencySource: native; viewer frame timing available; 1 frames in 5 s',
      'LatencyStagesMs (p50/p95): encode 9.6/9.6, host 0.4/0.4, network 6.0/6.0, buffer 14.0/14.0, decode 4.0/4.0, display 8.0/8.0, total 42.0/42.0',
      'LatencyClockErrorMs: 2.0',
      'LatencyKeyframes: 1, total p50 42.0 ms',
    ]);
    expect(latencyReportLines(null)).toEqual([]);
  });
});

describe('Stream stats', () => {
  const measured = () => {
    const tracker = new LatencyTracker();
    tracker.addProbeReply(
      probe([{ rtp: 987_654_321, readMs: 5000, encodeUs: 0 }], 5052, 5050),
      5054,
    );
    tracker.addViewerFrame(presented(987_654_321, 5000));
    return tracker.summary(5100);
  };

  test('shows each stage, and says what it could not measure', () => {
    const html = renderToStaticMarkup(createElement(LatencyStages, { summary: measured() }));
    expect(html).toContain('Latency by stage');
    // Host send 0.4, network 6.0, total from encoder output 32.4.
    expect(html).toContain('0.4 ms');
    expect(html).toContain('6.0 ms');
    expect(html).toContain('32.4 ms');
    expect(html).toContain('This host cannot time its encoder');
    expect(html).toContain('accurate to about ±2.0 ms');
    expect(html).not.toContain('does not report frame timing');
  });

  test('explains a relayed screen instead of showing an empty table', () => {
    const tracker = new LatencyTracker();
    tracker.addProbeReply({ client_sent_ms: 5050, host_ms: 5052 + OFFSET }, 5054);
    const html = renderToStaticMarkup(
      createElement(LatencyStages, { summary: tracker.summary(5100) }),
    );
    expect(html).toContain('Another participant is sending this screen');
    expect(html).not.toContain('<table');

    const idle = renderToStaticMarkup(
      createElement(LatencyStages, { summary: new LatencyTracker().summary(0) }),
    );
    expect(idle).toBe('');
  });

  test('the copied report keeps every latency line through redaction', () => {
    const summary = measured();
    const text = buildDiagnosticsReport({
      userAgent: 'Chrome/146.0.0.0',
      connectionState: 'connected',
      iceState: 'completed',
      stats: null,
      latency: summary,
    });
    for (const line of latencyReportLines(summary)) expect(text).toContain(line);
    expect(text).not.toContain('987654321'); // RTP identifiers never leave the page
  });
});
