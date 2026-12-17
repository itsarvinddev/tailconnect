import { afterEach, describe, expect, test } from 'bun:test';
import { SharedSpeakingMonitor } from './speakingMonitor';

describe('SharedSpeakingMonitor singleton AudioContext lifecycle', () => {
  const origAudioContext = globalThis.AudioContext;

  afterEach(() => {
    globalThis.AudioContext = origAudioContext;
  });

  test('shares ONE AudioContext across multiple streams and closes it when last unsubscribes', () => {
    let createdCount = 0;
    let closedCount = 0;
    const SILENCE_PCM = 128;
    const LOUD_PCM = 200;
    let currentAmplitude = SILENCE_PCM;

    class FakeAudioContext {
      constructor() {
        createdCount++;
      }
      createMediaStreamSource() {
        return { connect: () => {}, disconnect: () => {} };
      }
      createAnalyser() {
        return {
          fftSize: 256,
          frequencyBinCount: 128,
          getByteTimeDomainData(buf: Uint8Array) {
            buf.fill(currentAmplitude);
          },
        };
      }
      async close() {
        closedCount++;
      }
    }

    globalThis.AudioContext = FakeAudioContext as unknown as typeof AudioContext;

    const fakeStream = () =>
      ({
        getAudioTracks: () => [{ kind: 'audio', readyState: 'live' }],
      }) as unknown as MediaStream;

    const s1 = fakeStream();
    const s2 = fakeStream();
    const monitor = new SharedSpeakingMonitor();

    const events1: boolean[] = [];
    const events2: boolean[] = [];

    const unsub1a = monitor.subscribe(s1, (v) => events1.push(v));
    const unsub1b = monitor.subscribe(s1, () => {});
    const unsub2 = monitor.subscribe(s2, (v) => events2.push(v));

    expect(createdCount).toBe(1);
    expect(monitor.activeStreamCount).toBe(2);
    expect(monitor.hasAudioContext).toBe(true);

    currentAmplitude = LOUD_PCM;
    monitor.sampleOnce();
    expect(events1).toEqual([false, true]);
    expect(events2).toEqual([false, true]);

    monitor.sampleOnce();
    expect(events1).toEqual([false, true]);

    unsub1a();
    expect(monitor.activeStreamCount).toBe(2);
    unsub1b();
    expect(monitor.activeStreamCount).toBe(1);
    expect(closedCount).toBe(0);

    unsub2();
    expect(monitor.activeStreamCount).toBe(0);
    expect(monitor.hasAudioContext).toBe(false);
    expect(closedCount).toBe(1);
  });
});
