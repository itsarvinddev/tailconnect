import { applyAudioSinkId } from './devices';
import {
  isNoiseSuppressionSupported,
  MicNoiseSuppressionPipeline,
  type NoiseSuppressionMode,
} from './noiseSuppression';

export interface MicTestStartOptions {
  mode: NoiseSuppressionMode;
  deviceId?: string;
  speakerDeviceId?: string;
  monitorAudio: boolean;
  onLevel: (level01: number) => void;
  onOverload?: () => void;
}

const PCM_CENTER = 128;
const RMS_METER_GAIN = 3.8;
const LEVEL_POLL_INTERVAL_MS = 60;

export class MicLoopbackTester {
  private pipeline: MicNoiseSuppressionPipeline | null = null;
  private fallbackStream: MediaStream | null = null;
  private analyserCtx: AudioContext | null = null;
  private playbackEl: HTMLAudioElement | null = null;
  private rafId: number | null = null;
  private currentStream: MediaStream | null = null;
  private mode: NoiseSuppressionMode = 'off';
  private monitorAudio = false;
  private speakerDeviceId = '';

  async start(opts: MicTestStartOptions): Promise<NoiseSuppressionMode> {
    await this.dispose();
    this.mode = opts.mode;
    this.monitorAudio = opts.monitorAudio;
    this.speakerDeviceId = opts.speakerDeviceId ?? '';

    let track: MediaStreamTrack;
    if (opts.mode !== 'off' && isNoiseSuppressionSupported()) {
      const pipeline = new MicNoiseSuppressionPipeline({
        onOverload: opts.onOverload,
      });
      try {
        track = await pipeline.start({
          mode: opts.mode,
          deviceId: opts.deviceId || undefined,
        });
        this.pipeline = pipeline;
        this.mode = pipeline.getMode();
      } catch {
        await pipeline.dispose().catch(() => {});
        track = await this.capturePlainTrack(opts.deviceId);
        this.mode = 'off';
      }
    } else {
      track = await this.capturePlainTrack(opts.deviceId);
    }

    const stream = new MediaStream([track]);
    this.currentStream = stream;

    const AudioCtx = window.AudioContext;
    if (AudioCtx) {
      const ctx = new AudioCtx();
      this.analyserCtx = ctx;
      const src = ctx.createMediaStreamSource(stream);
      const analyser = ctx.createAnalyser();
      analyser.fftSize = 256;
      src.connect(analyser);
      const buf = new Uint8Array(analyser.frequencyBinCount);

      const tick = () => {
        if (!this.analyserCtx) return;
        analyser.getByteTimeDomainData(buf);
        let sum = 0;
        for (let i = 0; i < buf.length; i++) {
          const v = (buf[i] - PCM_CENTER) / PCM_CENTER;
          sum += v * v;
        }
        const rms = Math.sqrt(sum / buf.length);
        opts.onLevel(Math.min(1, rms * RMS_METER_GAIN));
        this.rafId = window.setTimeout(tick, LEVEL_POLL_INTERVAL_MS);
      };
      tick();
    }

    await this.syncMonitorPlayback();
    return this.mode;
  }

  async setMode(mode: NoiseSuppressionMode): Promise<NoiseSuppressionMode> {
    this.mode = mode;
    if (this.pipeline) {
      this.mode = await this.pipeline.setMode(mode);
      return this.mode;
    }
    return this.mode;
  }

  async setMonitorAudio(enabled: boolean): Promise<void> {
    this.monitorAudio = enabled;
    await this.syncMonitorPlayback();
  }

  async setSpeakerDevice(speakerDeviceId: string): Promise<void> {
    this.speakerDeviceId = speakerDeviceId;
    if (this.playbackEl) {
      await applyAudioSinkId(this.playbackEl, speakerDeviceId);
    }
  }

  private async capturePlainTrack(deviceId?: string): Promise<MediaStreamTrack> {
    const constraints: MediaTrackConstraints = {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
      ...(deviceId ? { deviceId: { exact: deviceId } } : {}),
    };
    let stream: MediaStream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({ audio: constraints, video: false });
    } catch {
      stream = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
        video: false,
      });
    }
    this.fallbackStream = stream;
    const track = stream.getAudioTracks()[0];
    if (!track) {
      throw new Error('Microphone returned no audio track');
    }
    return track;
  }

  private async syncMonitorPlayback(): Promise<void> {
    if (!this.monitorAudio || !this.currentStream) {
      if (this.playbackEl) {
        this.playbackEl.pause();
        this.playbackEl.srcObject = null;
        this.playbackEl = null;
      }
      return;
    }
    if (!this.playbackEl && typeof Audio !== 'undefined') {
      const el = new Audio();
      el.autoplay = true;
      this.playbackEl = el;
    }
    if (this.playbackEl) {
      this.playbackEl.srcObject = this.currentStream;
      if (this.speakerDeviceId) {
        await applyAudioSinkId(this.playbackEl, this.speakerDeviceId);
      }
      await this.playbackEl.play().catch(() => {});
    }
  }

  async dispose(): Promise<void> {
    if (this.rafId !== null) {
      window.clearTimeout(this.rafId);
      this.rafId = null;
    }
    if (this.playbackEl) {
      this.playbackEl.pause();
      this.playbackEl.srcObject = null;
      this.playbackEl = null;
    }
    if (this.analyserCtx) {
      await this.analyserCtx.close().catch(() => {});
      this.analyserCtx = null;
    }
    if (this.pipeline) {
      await this.pipeline.dispose().catch(() => {});
      this.pipeline = null;
    }
    if (this.fallbackStream) {
      for (const t of this.fallbackStream.getTracks()) {
        t.stop();
      }
      this.fallbackStream = null;
    }
    this.currentStream = null;
  }
}
