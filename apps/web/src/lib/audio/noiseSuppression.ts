import {
  GtcrnWorkletNode,
  loadGtcrn,
  loadRnnoise,
  NoiseGateWorkletNode,
  RnnoiseWorkletNode,
} from '@sapphi-red/web-noise-suppressor';
import gtcrnWasmUrl from '@sapphi-red/web-noise-suppressor/gtcrn.wasm?url';
import gtcrnWorkletUrl from '@sapphi-red/web-noise-suppressor/gtcrnWorklet.js?url';
// `no-inline` keeps the 1 KB gate worklet a real file: some engines are
// stricter about `addModule()` with data: URLs than about file URLs.
import noiseGateWorkletUrl from '@sapphi-red/web-noise-suppressor/noiseGateWorklet.js?url&no-inline';
import rnnoiseWasmUrl from '@sapphi-red/web-noise-suppressor/rnnoise.wasm?url';
import rnnoiseSimdWasmUrl from '@sapphi-red/web-noise-suppressor/rnnoise_simd.wasm?url';
import rnnoiseWorkletUrl from '@sapphi-red/web-noise-suppressor/rnnoiseWorklet.js?url';

/**
 * Real-time AI noise suppression for TailConnect Meet voice streams, running
 * entirely inside the browser via Web Audio `AudioWorklet` + WebAssembly.
 *
 * Nothing leaves the device: every frame is cleaned locally before WebRTC
 * transmission (outgoing mic) or before speaker playback (optional incoming
 * peer denoising), never touching desktop/system screen-share audio.
 *
 * Modes, lightest first:
 *  - `off`           browser `noiseSuppression` only (steady hum, no AI)
 *  - `rnnoise`       RNNoise (~150 KB WASM, SIMD auto-detected) — default
 *  - `rnnoise_gate`  RNNoise plus a noise gate for faint room bleed
 *  - `gtcrn`         GTCRN (~200 KB WASM) — stronger on non-stationary noise
 *                    (automatically falls back to `rnnoise` on load failure)
 *
 * An optional `UltraNodeFactory` can also be supplied to plug in a lazy-loaded
 * DeepFilterNet3 worklet without changing WebRTC or UI plumbing.
 */

export type NoiseSuppressionMode = 'off' | 'rnnoise' | 'rnnoise_gate' | 'gtcrn' | 'ultra';

export const NOISE_SUPPRESSION_MODES: readonly NoiseSuppressionMode[] = [
  'off',
  'rnnoise',
  'rnnoise_gate',
  'gtcrn',
  'ultra',
];

export interface UltraNodeFactory {
  /**
   * Optional lazy-loaded high-tier worklet factory (e.g. DeepFilterNet3 WASM).
   * When supplied, `gtcrn` mode can delegate to it or fall back to RNNoise.
   */
  createNode: (ctx: AudioContext) => Promise<{
    node: AudioWorkletNode;
    dispose: () => void;
  }>;
}

const MODE_STORAGE_KEY = 'tailassist.noiseSuppression';
const INCOMING_STORAGE_KEY = 'tailassist.incomingNoiseSuppression';
const DEFAULT_MODE: NoiseSuppressionMode = 'rnnoise';
const SAMPLE_RATE = 48_000;
const FRAME_CHANNELS = 1;

// Share cached WASM binaries across outgoing mic and incoming peer denoisers
// so toggling or joining calls never re-fetches or re-downloads WASM bytes.
let sharedRnnoiseBinaryPromise: Promise<ArrayBuffer> | null = null;
let sharedGtcrnBinaryPromise: Promise<ArrayBuffer> | null = null;

function getSharedRnnoiseBinary(): Promise<ArrayBuffer> {
  if (!sharedRnnoiseBinaryPromise) {
    sharedRnnoiseBinaryPromise = loadRnnoise({
      url: rnnoiseWasmUrl,
      simdUrl: rnnoiseSimdWasmUrl,
    }).catch((err) => {
      sharedRnnoiseBinaryPromise = null;
      throw err;
    });
  }
  return sharedRnnoiseBinaryPromise;
}

function getSharedGtcrnBinary(): Promise<ArrayBuffer> {
  if (!sharedGtcrnBinaryPromise) {
    sharedGtcrnBinaryPromise = loadGtcrn({ url: gtcrnWasmUrl }).catch((err) => {
      sharedGtcrnBinaryPromise = null;
      throw err;
    });
  }
  return sharedGtcrnBinaryPromise;
}

export function isNoiseSuppressionMode(value: unknown): value is NoiseSuppressionMode {
  return (
    typeof value === 'string' && (NOISE_SUPPRESSION_MODES as readonly string[]).includes(value)
  );
}

/** Reads the persisted outgoing mic mode, falling back to the default. */
export function loadNoiseSuppressionMode(): NoiseSuppressionMode {
  try {
    const raw = window.localStorage.getItem(MODE_STORAGE_KEY);
    return isNoiseSuppressionMode(raw) ? raw : DEFAULT_MODE;
  } catch {
    return DEFAULT_MODE;
  }
}

export function saveNoiseSuppressionMode(mode: NoiseSuppressionMode): void {
  try {
    window.localStorage.setItem(MODE_STORAGE_KEY, mode);
  } catch {
    // Storage can be unavailable (private mode, sandboxed iframe).
  }
}

/** Reads whether Discord-style incoming peer voice denoising is enabled. */
export function loadIncomingDenoiseEnabled(): boolean {
  try {
    return window.localStorage.getItem(INCOMING_STORAGE_KEY) === 'on';
  } catch {
    return false;
  }
}

export function saveIncomingDenoiseEnabled(enabled: boolean): void {
  try {
    window.localStorage.setItem(INCOMING_STORAGE_KEY, enabled ? 'on' : 'off');
  } catch {
    // Ignore storage write errors.
  }
}

/** AudioWorklet + WASM suppression needs a secure context and Web Audio support. */
export function isNoiseSuppressionSupported(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.AudioContext !== 'undefined' &&
    typeof AudioWorkletNode !== 'undefined' &&
    typeof navigator !== 'undefined' &&
    !!navigator.mediaDevices?.getUserMedia
  );
}

export interface MicPipelineOptions {
  mode?: NoiseSuppressionMode;
  deviceId?: string;
  ultraFactory?: UltraNodeFactory;
  /** Called if DeepFilterNet3 Ultra exceeds real-time CPU load budget. */
  onOverload?: (load: number) => void;
}

export class MicNoiseSuppressionPipeline {
  private ctx: AudioContext | null = null;
  private rawStream: MediaStream | null = null;
  private sourceNode: MediaStreamAudioSourceNode | null = null;
  private destinationNode: MediaStreamAudioDestinationNode | null = null;
  private bypassNode: GainNode | null = null;

  private processorNodes: AudioNode[] = [];
  private disposers: Array<() => void> = [];

  private readonly loadedWorklets = new Set<string>();
  private mode: NoiseSuppressionMode = 'off';
  private ultraFactory?: UltraNodeFactory;
  private onOverload?: (load: number) => void;
  private switchSeq = 0;

  constructor(options?: { ultraFactory?: UltraNodeFactory; onOverload?: (load: number) => void }) {
    this.ultraFactory = options?.ultraFactory;
    this.onOverload = options?.onOverload;
  }

  /**
   * Captures the microphone and returns the processed track to send over
   * WebRTC. Must be called from a user gesture (mic toggle).
   */
  async start(options: MicPipelineOptions = {}): Promise<MediaStreamTrack> {
    if (this.ctx) {
      await this.dispose();
    }

    if (options.ultraFactory) {
      this.ultraFactory = options.ultraFactory;
    }
    if (options.onOverload) {
      this.onOverload = options.onOverload;
    }

    const mode = options.mode ?? loadNoiseSuppressionMode();

    // Browser noise suppression and an AI model double-filter and make voices
    // sound underwater, so the built-in filter is only used in `off` mode.
    this.rawStream = await navigator.mediaDevices.getUserMedia({
      audio: {
        deviceId: options.deviceId ? { exact: options.deviceId } : undefined,
        channelCount: FRAME_CHANNELS,
        sampleRate: SAMPLE_RATE,
        echoCancellation: true,
        autoGainControl: true,
        noiseSuppression: mode === 'off',
      },
      video: false,
    });

    this.ctx = new AudioContext({ sampleRate: SAMPLE_RATE, latencyHint: 'interactive' });
    if (this.ctx.state === 'suspended') {
      await this.ctx.resume();
    }

    this.sourceNode = this.ctx.createMediaStreamSource(this.rawStream);
    this.destinationNode = this.ctx.createMediaStreamDestination();
    this.bypassNode = this.ctx.createGain();
    this.bypassNode.gain.value = 1;

    await this.setMode(mode);

    const track = this.destinationNode.stream.getAudioTracks()[0];
    if (!track) {
      await this.dispose();
      throw new Error('Audio pipeline produced no output track');
    }
    return track;
  }

  /**
   * Rebuilds the graph for `mode` without touching the outgoing track.
   * Automatically falls back to `rnnoise` (or bypass `off`) if a heavier model
   * fails to initialize, and cancels stale concurrent switches safely.
   */
  async setMode(mode: NoiseSuppressionMode): Promise<NoiseSuppressionMode> {
    const { ctx, sourceNode, destinationNode, bypassNode } = this;
    if (!ctx || !sourceNode || !destinationNode || !bypassNode) {
      throw new Error('Pipeline not started. Call start() first.');
    }

    const seq = ++this.switchSeq;

    const rawTrack = this.rawStream?.getAudioTracks()[0];
    if (rawTrack) {
      try {
        await rawTrack.applyConstraints({ noiseSuppression: mode === 'off' });
      } catch {
        // Some WebViews ignore dynamic applyConstraints; the graph still applies.
      }
    }
    if (seq !== this.switchSeq || !this.ctx) return this.mode;

    this.teardownProcessors();

    if (mode === 'off') {
      sourceNode.connect(bypassNode);
      bypassNode.connect(destinationNode);
      this.mode = 'off';
      return this.mode;
    }

    if (mode === 'ultra') {
      try {
        const factory =
          this.ultraFactory ??
          (await import('./deepFilterNet3')).createDeepFilterNet3UltraFactory({
            onOverload: (load) => {
              this.onOverload?.(load);
            },
          });
        const { node, dispose } = await factory.createNode(ctx);
        if (seq !== this.switchSeq || !this.ctx) {
          dispose();
          return this.mode;
        }
        sourceNode.connect(node);
        node.connect(destinationNode);
        this.processorNodes.push(node);
        this.disposers.push(dispose);
        this.mode = 'ultra';
        return this.mode;
      } catch {
        // Ultra pack missing, offline, or failed compile — fall back smoothly to RNNoise.
        if (seq !== this.switchSeq || !this.ctx) return this.mode;
      }
    }

    if (mode === 'gtcrn') {
      try {
        const node = await this.createGtcrnNode(ctx, seq);
        if (!node) return this.mode;
        sourceNode.connect(node);
        node.connect(destinationNode);
        this.mode = 'gtcrn';
        return this.mode;
      } catch {
        // Graceful auto-fallback to lightweight RNNoise so calls never drop.
        if (seq !== this.switchSeq || !this.ctx) return this.mode;
      }
    }

    try {
      const rnnoise = await this.createRnnoiseNode(ctx, seq);
      if (!rnnoise) return this.mode;

      if (mode === 'rnnoise_gate') {
        await this.ensureWorklet(ctx, noiseGateWorkletUrl);
        if (seq !== this.switchSeq || !this.ctx) {
          this.teardownProcessors();
          return this.mode;
        }
        const gate = new NoiseGateWorkletNode(ctx, {
          openThreshold: -45,
          closeThreshold: -52,
          holdMs: 250,
          maxChannels: FRAME_CHANNELS,
        });
        sourceNode.connect(rnnoise);
        rnnoise.connect(gate);
        gate.connect(destinationNode);
        this.processorNodes.push(gate);
        this.mode = 'rnnoise_gate';
        return this.mode;
      }

      sourceNode.connect(rnnoise);
      rnnoise.connect(destinationNode);
      this.mode = 'rnnoise';
      return this.mode;
    } catch {
      if (seq !== this.switchSeq || !this.ctx) return this.mode;
      this.teardownProcessors();
      sourceNode.connect(bypassNode);
      bypassNode.connect(destinationNode);
      this.mode = 'off';
      return this.mode;
    }
  }

  getMode(): NoiseSuppressionMode {
    return this.mode;
  }

  getProcessedTrack(): MediaStreamTrack | null {
    return this.destinationNode?.stream.getAudioTracks()[0] ?? null;
  }

  /** Releases WASM memory, stops the microphone, and closes the AudioContext. */
  async dispose(): Promise<void> {
    this.switchSeq += 1;
    this.teardownProcessors();

    this.sourceNode?.disconnect();
    this.bypassNode?.disconnect();
    this.destinationNode?.disconnect();

    for (const track of this.rawStream?.getTracks() ?? []) {
      track.onended = null;
      track.stop();
    }

    if (this.ctx && this.ctx.state !== 'closed') {
      await this.ctx.close().catch(() => {});
    }

    this.ctx = null;
    this.rawStream = null;
    this.sourceNode = null;
    this.destinationNode = null;
    this.bypassNode = null;
    this.loadedWorklets.clear();
    this.mode = 'off';
  }

  private async createRnnoiseNode(
    ctx: AudioContext,
    seq: number,
  ): Promise<RnnoiseWorkletNode | null> {
    const binary = await getSharedRnnoiseBinary();
    await this.ensureWorklet(ctx, rnnoiseWorkletUrl);
    if (seq !== this.switchSeq || !this.ctx) return null;

    // The worklet transfers the ArrayBuffer to the audio thread, so hand it a
    // copy — otherwise toggling modes detaches the cached binary.
    const node = new RnnoiseWorkletNode(ctx, {
      wasmBinary: binary.slice(0),
      maxChannels: FRAME_CHANNELS,
    });
    this.processorNodes.push(node);
    this.disposers.push(() => node.destroy());
    return node;
  }

  private async createGtcrnNode(ctx: AudioContext, seq: number): Promise<GtcrnWorkletNode | null> {
    const binary = await getSharedGtcrnBinary();
    await this.ensureWorklet(ctx, gtcrnWorkletUrl);
    if (seq !== this.switchSeq || !this.ctx) return null;

    const node = new GtcrnWorkletNode(ctx, {
      wasmBinary: binary.slice(0),
      maxChannels: FRAME_CHANNELS,
    });
    this.processorNodes.push(node);
    this.disposers.push(() => node.destroy());
    return node;
  }

  private async ensureWorklet(ctx: AudioContext, moduleUrl: string): Promise<void> {
    if (this.loadedWorklets.has(moduleUrl)) return;
    await ctx.audioWorklet.addModule(moduleUrl);
    this.loadedWorklets.add(moduleUrl);
  }

  private teardownProcessors(): void {
    this.sourceNode?.disconnect();
    this.bypassNode?.disconnect();

    for (const node of this.processorNodes) {
      try {
        node.disconnect();
      } catch {
        // Already disconnected.
      }
    }
    for (const dispose of this.disposers) {
      try {
        dispose();
      } catch {
        // The AudioContext may already be closing.
      }
    }

    this.processorNodes = [];
    this.disposers = [];
  }
}

/**
 * Optional Discord-style local denoiser for an incoming remote Meet peer's
 * voice stream. Runs RNNoise locally on the listener's CPU and outputs a
 * cleaned `MediaStream` for `<audio>` playback without affecting system audio.
 */
export class IncomingAudioDenoiser {
  private ctx: AudioContext | null = null;
  private sourceNode: MediaStreamAudioSourceNode | null = null;
  private rnnoiseNode: RnnoiseWorkletNode | null = null;
  private destinationNode: MediaStreamAudioDestinationNode | null = null;
  private disposed = false;

  async attach(remoteStream: MediaStream): Promise<MediaStream> {
    if (this.ctx) {
      await this.dispose();
    }
    this.disposed = false;

    const ctx = new AudioContext({ sampleRate: SAMPLE_RATE, latencyHint: 'interactive' });
    this.ctx = ctx;

    try {
      if (ctx.state === 'suspended') {
        await ctx.resume();
      }
      const binary = await getSharedRnnoiseBinary();
      await ctx.audioWorklet.addModule(rnnoiseWorkletUrl);

      if (this.disposed) {
        await ctx.close().catch(() => {});
        return remoteStream;
      }

      const source = ctx.createMediaStreamSource(remoteStream);
      const rnnoise = new RnnoiseWorkletNode(ctx, {
        wasmBinary: binary.slice(0),
        maxChannels: FRAME_CHANNELS,
      });
      const dest = ctx.createMediaStreamDestination();

      source.connect(rnnoise);
      rnnoise.connect(dest);

      this.sourceNode = source;
      this.rnnoiseNode = rnnoise;
      this.destinationNode = dest;
      return dest.stream;
    } catch {
      await this.dispose();
      return remoteStream;
    }
  }

  async dispose(): Promise<void> {
    this.disposed = true;
    try {
      this.sourceNode?.disconnect();
    } catch {
      // ignore
    }
    try {
      this.rnnoiseNode?.disconnect();
      this.rnnoiseNode?.destroy();
    } catch {
      // ignore
    }
    try {
      this.destinationNode?.disconnect();
    } catch {
      // ignore
    }
    if (this.ctx && this.ctx.state !== 'closed') {
      await this.ctx.close().catch(() => {});
    }
    this.ctx = null;
    this.sourceNode = null;
    this.rnnoiseNode = null;
    this.destinationNode = null;
  }
}
