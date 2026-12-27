import {
  GtcrnWorkletNode,
  loadGtcrn,
  loadRnnoise,
  NoiseGateWorkletNode,
  RnnoiseWorkletNode,
} from '@sapphi-red/web-noise-suppressor';
import gtcrnWasmUrl from '@sapphi-red/web-noise-suppressor/gtcrn.wasm?url';
import gtcrnWorkletUrl from '@sapphi-red/web-noise-suppressor/gtcrnWorklet.js?url';
// AudioWorklet.addModule() rejects data: URLs in some browsers, so keep this <4 KB worklet as a separate asset.
import noiseGateWorkletUrl from '@sapphi-red/web-noise-suppressor/noiseGateWorklet.js?url&no-inline';
import rnnoiseWasmUrl from '@sapphi-red/web-noise-suppressor/rnnoise.wasm?url';
import rnnoiseSimdWasmUrl from '@sapphi-red/web-noise-suppressor/rnnoise_simd.wasm?url';
import rnnoiseWorkletUrl from '@sapphi-red/web-noise-suppressor/rnnoiseWorklet.js?url';

export type NoiseSuppressionMode = 'off' | 'rnnoise' | 'rnnoise_gate' | 'gtcrn' | 'ultra';

export const NOISE_SUPPRESSION_MODES: readonly NoiseSuppressionMode[] = [
  'off',
  'rnnoise',
  'rnnoise_gate',
  'gtcrn',
  'ultra',
];

export interface UltraNodeFactory {
  createNode: (ctx: AudioContext) => Promise<{
    node: AudioWorkletNode;
    dispose: () => void;
  }>;
}

const MODE_STORAGE_KEY = 'tailconnect.noiseSuppression';
const INCOMING_STORAGE_KEY = 'tailconnect.incomingNoiseSuppression';
const DEFAULT_MODE: NoiseSuppressionMode = 'rnnoise';
const SAMPLE_RATE = 48_000;
const FRAME_CHANNELS = 1;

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
  } catch {}
}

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
  } catch {}
}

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
    const useBrowserNoiseSuppression = mode === 'off';

    this.rawStream = await navigator.mediaDevices.getUserMedia({
      audio: {
        deviceId: options.deviceId ? { exact: options.deviceId } : undefined,
        channelCount: FRAME_CHANNELS,
        sampleRate: SAMPLE_RATE,
        echoCancellation: true,
        autoGainControl: true,
        noiseSuppression: useBrowserNoiseSuppression,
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
    const input = this.rawStream.getAudioTracks()[0];
    if (input)
      input.onended = () => {
        track.stop();
        track.dispatchEvent(new Event('ended'));
      };
    return track;
  }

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
      } catch {}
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
      } catch {}
    }
    for (const dispose of this.disposers) {
      try {
        dispose();
      } catch {}
    }

    this.processorNodes = [];
    this.disposers = [];
  }
}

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
    } catch {}
    try {
      this.rnnoiseNode?.disconnect();
      this.rnnoiseNode?.destroy();
    } catch {}
    try {
      this.destinationNode?.disconnect();
    } catch {}
    if (this.ctx && this.ctx.state !== 'closed') {
      await this.ctx.close().catch(() => {});
    }
    this.ctx = null;
    this.sourceNode = null;
    this.rnnoiseNode = null;
    this.destinationNode = null;
  }
}
