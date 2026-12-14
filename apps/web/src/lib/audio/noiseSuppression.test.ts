import { afterEach, describe, expect, mock, test } from 'bun:test';

class FakeNode {
  connections: FakeNode[] = [];
  disconnected = 0;
  destroyed = 0;
  options?: { wasmBinary?: ArrayBuffer };

  constructor(_ctx?: unknown, options?: { wasmBinary?: ArrayBuffer }) {
    this.options = options;
  }

  connect(dest: FakeNode) {
    this.connections.push(dest);
    return dest;
  }

  disconnect() {
    this.disconnected += 1;
    this.connections = [];
  }

  destroy() {
    this.destroyed += 1;
  }
}

class FakeGainNode extends FakeNode {
  gain = { value: 1 };
}

const sharedRnnoiseBuf = new ArrayBuffer(16);
const sharedGtcrnBuf = new ArrayBuffer(24);
let failGtcrnLoad = false;
const createdRnnoiseNodes: FakeNode[] = [];
const createdGateNodes: FakeNode[] = [];
const createdGtcrnNodes: FakeNode[] = [];

// Provide minimal AudioWorkletNode + mock Vite `?url` assets & suppressor package
// so Bun's test runner tests real graph wiring, fallback, and buffer cloning.
(globalThis as { AudioWorkletNode?: unknown }).AudioWorkletNode = FakeNode;

mock.module('@sapphi-red/web-noise-suppressor', () => ({
  loadRnnoise: async () => sharedRnnoiseBuf,
  loadGtcrn: async () => {
    if (failGtcrnLoad) throw new Error('simulated GTCRN WASM compile failure');
    return sharedGtcrnBuf;
  },
  RnnoiseWorkletNode: class MockRnnoise extends FakeNode {
    constructor(ctx: unknown, opts: { wasmBinary?: ArrayBuffer }) {
      super(ctx, opts);
      createdRnnoiseNodes.push(this);
    }
  },
  NoiseGateWorkletNode: class MockGate extends FakeNode {
    constructor(ctx: unknown, opts: { wasmBinary?: ArrayBuffer }) {
      super(ctx, opts);
      createdGateNodes.push(this);
    }
  },
  GtcrnWorkletNode: class MockGtcrn extends FakeNode {
    constructor(ctx: unknown, opts: { wasmBinary?: ArrayBuffer }) {
      super(ctx, opts);
      createdGtcrnNodes.push(this);
    }
  },
}));
mock.module('@sapphi-red/web-noise-suppressor/gtcrn.wasm?url', () => ({
  default: '/assets/gtcrn.wasm',
}));
mock.module('@sapphi-red/web-noise-suppressor/gtcrnWorklet.js?url', () => ({
  default: '/assets/gtcrnWorklet.js',
}));
mock.module('@sapphi-red/web-noise-suppressor/noiseGateWorklet.js?url&no-inline', () => ({
  default: '/assets/noiseGateWorklet.js',
}));
mock.module('@sapphi-red/web-noise-suppressor/rnnoise.wasm?url', () => ({
  default: '/assets/rnnoise.wasm',
}));
mock.module('@sapphi-red/web-noise-suppressor/rnnoise_simd.wasm?url', () => ({
  default: '/assets/rnnoise_simd.wasm',
}));
mock.module('@sapphi-red/web-noise-suppressor/rnnoiseWorklet.js?url', () => ({
  default: '/assets/rnnoiseWorklet.js',
}));

const {
  IncomingAudioDenoiser,
  isNoiseSuppressionMode,
  loadIncomingDenoiseEnabled,
  loadNoiseSuppressionMode,
  MicNoiseSuppressionPipeline,
  saveIncomingDenoiseEnabled,
  saveNoiseSuppressionMode,
} = await import('./noiseSuppression');

function installAudioMocks() {
  const capturedConstraints: MediaStreamConstraints[] = [];
  const appliedConstraints: MediaTrackConstraints[] = [];
  let rawTrackStopped = false;
  let contextClosed = false;

  const rawTrack = {
    stop() {
      rawTrackStopped = true;
    },
    onended: null as (() => void) | null,
    async applyConstraints(c: MediaTrackConstraints) {
      appliedConstraints.push(c);
    },
  };

  const processedTrack = { id: 'processed-track-1', kind: 'audio' };
  const destStream = {
    id: 'processed-stream-1',
    getAudioTracks: () => [processedTrack],
  };

  const sourceNode = new FakeNode();
  const bypassNode = new FakeGainNode();
  const destinationNode = Object.assign(new FakeNode(), {
    stream: destStream,
  });

  const fakeContext = {
    state: 'running',
    sampleRate: 48_000,
    audioWorklet: {
      addModule: async () => {},
    },
    resume: async () => {},
    close: async () => {
      contextClosed = true;
      fakeContext.state = 'closed';
    },
    createMediaStreamSource: () => sourceNode,
    createMediaStreamDestination: () => destinationNode,
    createGain: () => bypassNode,
  };

  const prevWindow = (globalThis as { window?: unknown }).window;
  const prevNavigator = (globalThis as { navigator?: unknown }).navigator;
  const prevAudioContext = (globalThis as { AudioContext?: unknown }).AudioContext;

  const store = new Map<string, string>();
  Object.defineProperty(globalThis, 'window', {
    configurable: true,
    writable: true,
    value: {
      localStorage: {
        getItem: (k: string) => store.get(k) ?? null,
        setItem: (k: string, v: string) => store.set(k, v),
      },
      AudioContext: function MockAudioContext() {
        return fakeContext;
      },
    },
  });
  Object.defineProperty(globalThis, 'AudioContext', {
    configurable: true,
    writable: true,
    value: function MockAudioContext() {
      return fakeContext;
    },
  });
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    writable: true,
    value: {
      mediaDevices: {
        getUserMedia: async (constraints: MediaStreamConstraints) => {
          capturedConstraints.push(constraints);
          return {
            getAudioTracks: () => [rawTrack],
            getTracks: () => [rawTrack],
          };
        },
      },
    },
  });

  return {
    capturedConstraints,
    appliedConstraints,
    processedTrack,
    destStream,
    sourceNode,
    bypassNode,
    destinationNode,
    isRawTrackStopped: () => rawTrackStopped,
    isContextClosed: () => contextClosed,
    restore() {
      Object.defineProperty(globalThis, 'window', {
        configurable: true,
        writable: true,
        value: prevWindow,
      });
      Object.defineProperty(globalThis, 'navigator', {
        configurable: true,
        writable: true,
        value: prevNavigator,
      });
      Object.defineProperty(globalThis, 'AudioContext', {
        configurable: true,
        writable: true,
        value: prevAudioContext,
      });
    },
  };
}

let activeMocks: ReturnType<typeof installAudioMocks> | null = null;

afterEach(() => {
  activeMocks?.restore();
  activeMocks = null;
  failGtcrnLoad = false;
  createdRnnoiseNodes.length = 0;
  createdGateNodes.length = 0;
  createdGtcrnNodes.length = 0;
});

describe('noise suppression mode & storage helpers', () => {
  test('validates known modes and rejects unknown values', () => {
    expect(isNoiseSuppressionMode('off')).toBe(true);
    expect(isNoiseSuppressionMode('rnnoise')).toBe(true);
    expect(isNoiseSuppressionMode('rnnoise_gate')).toBe(true);
    expect(isNoiseSuppressionMode('gtcrn')).toBe(true);
    expect(isNoiseSuppressionMode('ultra')).toBe(true);
    expect(isNoiseSuppressionMode('krisp')).toBe(false);
    expect(isNoiseSuppressionMode(null)).toBe(false);
  });

  test('persists outgoing mode and incoming voice denoise flag', () => {
    activeMocks = installAudioMocks();
    expect(loadNoiseSuppressionMode()).toBe('rnnoise');
    saveNoiseSuppressionMode('gtcrn');
    expect(loadNoiseSuppressionMode()).toBe('gtcrn');

    expect(loadIncomingDenoiseEnabled()).toBe(false);
    saveIncomingDenoiseEnabled(true);
    expect(loadIncomingDenoiseEnabled()).toBe(true);
  });
});

describe('MicNoiseSuppressionPipeline', () => {
  test('disables browser noiseSuppression for AI modes, clones WASM ArrayBuffers, and preserves output track across live switches', async () => {
    activeMocks = installAudioMocks();
    const pipeline = new MicNoiseSuppressionPipeline();

    const track = await pipeline.start({ mode: 'rnnoise' });
    expect(track).toBe(activeMocks.processedTrack as unknown as MediaStreamTrack);
    expect(pipeline.getMode()).toBe('rnnoise');

    // Browser noiseSuppression MUST be false when AI suppression is active.
    const audioConstraint = activeMocks.capturedConstraints[0]?.audio as MediaTrackConstraints;
    expect(audioConstraint.noiseSuppression).toBe(false);
    expect(audioConstraint.echoCancellation).toBe(true);
    expect(audioConstraint.sampleRate).toBe(48_000);

    // Must clone ArrayBuffer via slice(0) so cached binary never detaches on transfer.
    expect(createdRnnoiseNodes).toHaveLength(1);
    expect(createdRnnoiseNodes[0]?.options?.wasmBinary).not.toBe(sharedRnnoiseBuf);
    expect(createdRnnoiseNodes[0]?.options?.wasmBinary?.byteLength).toBe(16);

    // Live-switch to rnnoise_gate -> off -> rnnoise without dropping the outgoing track.
    expect(await pipeline.setMode('rnnoise_gate')).toBe('rnnoise_gate');
    expect(createdRnnoiseNodes[0]?.destroyed).toBe(1);
    expect(createdGateNodes).toHaveLength(1);
    expect(pipeline.getProcessedTrack()).toBe(track);

    expect(await pipeline.setMode('off')).toBe('off');
    expect(activeMocks.appliedConstraints.at(-1)?.noiseSuppression).toBe(true);
    expect(activeMocks.sourceNode.connections).toContain(activeMocks.bypassNode);

    await pipeline.dispose();
    expect(activeMocks.isRawTrackStopped()).toBe(true);
    expect(activeMocks.isContextClosed()).toBe(true);
  });

  test('supports custom UltraNodeFactory and automatically falls back to RNNoise on Ultra failure', async () => {
    activeMocks = installAudioMocks();
    failGtcrnLoad = true;

    const pipeline = new MicNoiseSuppressionPipeline({
      ultraFactory: {
        createNode: async () => {
          throw new Error('simulated DeepFilterNet3 overload');
        },
      },
    });

    const track = await pipeline.start({ mode: 'ultra' });
    expect(track).toBe(activeMocks.processedTrack as unknown as MediaStreamTrack);
    expect(pipeline.getMode()).toBe('rnnoise');
    expect(createdRnnoiseNodes).toHaveLength(1);

    await pipeline.dispose();
  });
});

describe('IncomingAudioDenoiser', () => {
  test('routes incoming remote stream through RNNoise and cleans up on dispose', async () => {
    activeMocks = installAudioMocks();
    const denoiser = new IncomingAudioDenoiser();
    const fakeRemote = { id: 'remote-peer-stream' } as unknown as MediaStream;

    const cleaned = await denoiser.attach(fakeRemote);
    expect(cleaned).toBe(activeMocks.destStream as unknown as MediaStream);
    expect(createdRnnoiseNodes).toHaveLength(1);
    expect(activeMocks.sourceNode.connections).toContain(createdRnnoiseNodes[0]);

    await denoiser.dispose();
    expect(createdRnnoiseNodes[0]?.destroyed).toBe(1);
    expect(activeMocks.isContextClosed()).toBe(true);
  });
});
