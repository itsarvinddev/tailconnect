import { describe, expect, mock, test } from 'bun:test';

// Bun has no Vite URL loader or Web Audio runtime. Keep the real sharer code.
const audioNode = globalThis.AudioWorkletNode;
globalThis.AudioWorkletNode ??= class {} as typeof AudioWorkletNode;
for (const asset of [
  'gtcrn.wasm?url',
  'gtcrnWorklet.js?url',
  'noiseGateWorklet.js?url&no-inline',
  'rnnoise.wasm?url',
  'rnnoise_simd.wasm?url',
  'rnnoiseWorklet.js?url',
]) {
  mock.module(`@sapphi-red/web-noise-suppressor/${asset}`, () => ({
    default: `/assets/${asset.split('?')[0]}`,
  }));
}
const { TailAssistHostSharer } = await import('./webrtc');
globalThis.AudioWorkletNode = audioNode;

type Encoding = { maxFramerate?: number; maxBitrate?: number };

// A sender whose setParameters stays pending until the test releases it.
function slowSender() {
  let current: Encoding = {};
  const pending: Array<() => void> = [];
  const sender = {
    track: null,
    getParameters: () => ({ encodings: [{ ...current }] }),
    setParameters: (params: { encodings: Encoding[] }) =>
      new Promise<void>((resolve) => {
        pending.push(() => {
          current = { ...params.encodings[0] };
          resolve();
        });
      }),
  };
  return {
    sender,
    current: () => current,
    // Applies are queued, so a call may start only after the one before it
    // settles. Keep releasing until a tick passes with nothing pending.
    releaseAll: async () => {
      for (;;) {
        await new Promise((r) => setTimeout(r, 0));
        const next = pending.shift();
        if (!next) return;
        next();
      }
    },
  };
}

const clarity = {
  profile: 'static_clarity',
  bitrate_kbps: 600,
  max_width: 1280,
  max_height: 720,
  target_fps: 5,
};
const high = {
  profile: '4k_60',
  bitrate_kbps: 20000,
  max_width: 3840,
  max_height: 2160,
  target_fps: 60,
};

describe('screen sharer rungs', () => {
  test('a rung that arrives while the previous one is applied is not lost', async () => {
    const sharer = new TailAssistHostSharer({
      roomId: 'room',
      token: 'token',
      onStateChange: () => {},
      onLocalStream: () => {},
    });
    const fake = slowSender();
    const internal = sharer as unknown as {
      videoSender: unknown;
      applyQualityOverride: (payload: typeof high) => Promise<void>;
    };
    internal.videoSender = fake.sender;

    const first = internal.applyQualityOverride(high);
    await fake.releaseAll();
    await first;
    expect(fake.current().maxFramerate).toBe(60);

    // The host lowers the rung, then raises it again before the browser
    // has finished applying the lower one.
    const down = internal.applyQualityOverride(clarity);
    const up = internal.applyQualityOverride(high);
    await fake.releaseAll();
    await Promise.all([down, up]);
    expect(fake.current().maxFramerate).toBe(60);
  });
});
