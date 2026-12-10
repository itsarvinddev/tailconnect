import type { MicNoiseSuppressionPipeline, NoiseSuppressionMode } from './noiseSuppression';

export type MediaDeviceKindKey = 'mic' | 'cam' | 'speaker';

export interface MediaDeviceOption {
  deviceId: string;
  label: string;
  kind: 'audioinput' | 'videoinput' | 'audiooutput';
}

export interface MediaDeviceSnapshot {
  mics: MediaDeviceOption[];
  cams: MediaDeviceOption[];
  speakers: MediaDeviceOption[];
  sinkIdSupported: boolean;
}

export interface PreferredMediaDevices {
  micDeviceId: string;
  camDeviceId: string;
  speakerDeviceId: string;
}

const STORAGE_KEYS: Record<MediaDeviceKindKey, string> = {
  mic: 'tailassist.media.micDeviceId',
  cam: 'tailassist.media.camDeviceId',
  speaker: 'tailassist.media.speakerDeviceId',
};

/** Checks whether the browser supports HTMLMediaElement.setSinkId() for speaker routing. */
export function isAudioSinkSupported(): boolean {
  if (typeof HTMLMediaElement === 'undefined') return false;
  return (
    typeof (HTMLMediaElement.prototype as HTMLMediaElement & { setSinkId?: unknown }).setSinkId ===
    'function'
  );
}

/** Loads persisted preferred mic/camera/speaker device IDs from localStorage. */
export function loadPreferredDevices(): PreferredMediaDevices {
  try {
    return {
      micDeviceId: window.localStorage.getItem(STORAGE_KEYS.mic) ?? '',
      camDeviceId: window.localStorage.getItem(STORAGE_KEYS.cam) ?? '',
      speakerDeviceId: window.localStorage.getItem(STORAGE_KEYS.speaker) ?? '',
    };
  } catch {
    return { micDeviceId: '', camDeviceId: '', speakerDeviceId: '' };
  }
}

/** Persists a preferred mic, camera, or speaker device ID (empty string resets to OS default). */
export function savePreferredDevice(kind: MediaDeviceKindKey, deviceId: string): void {
  try {
    const clean = deviceId.trim();
    if (!clean) {
      window.localStorage.removeItem(STORAGE_KEYS[kind]);
    } else {
      window.localStorage.setItem(STORAGE_KEYS[kind], clean);
    }
  } catch {
    // ignore storage failures in private browsing
  }
}

/**
 * Enumerates available microphones, cameras, and output speakers, providing
 * clean human labels even before media permissions reveal hardware names.
 */
export async function enumerateMediaDevices(): Promise<MediaDeviceSnapshot> {
  const sinkIdSupported = isAudioSinkSupported();
  if (typeof navigator === 'undefined' || !navigator.mediaDevices?.enumerateDevices) {
    return { mics: [], cams: [], speakers: [], sinkIdSupported };
  }

  try {
    const raw = await navigator.mediaDevices.enumerateDevices();
    const mics: MediaDeviceOption[] = [];
    const cams: MediaDeviceOption[] = [];
    const speakers: MediaDeviceOption[] = [];

    for (const d of raw) {
      if (!d.deviceId) continue;
      if (d.kind === 'audioinput') {
        mics.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Microphone ${mics.length + 1}`,
          kind: 'audioinput',
        });
      } else if (d.kind === 'videoinput') {
        cams.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Camera ${cams.length + 1}`,
          kind: 'videoinput',
        });
      } else if (d.kind === 'audiooutput') {
        speakers.push({
          deviceId: d.deviceId,
          label: d.label.trim() || `Speaker ${speakers.length + 1}`,
          kind: 'audiooutput',
        });
      }
    }

    return { mics, cams, speakers, sinkIdSupported };
  } catch {
    return { mics: [], cams: [], speakers: [], sinkIdSupported };
  }
}

type SinkCapableElement = HTMLMediaElement & {
  setSinkId?: (sinkId: string) => Promise<void>;
};

/**
 * Routes an HTMLAudioElement or HTMLVideoElement to the chosen output speaker
 * when supported by the browser. Silently no-ops on unsupported browsers.
 */
export async function applyAudioSinkId(
  el: HTMLMediaElement | null,
  sinkId: string,
): Promise<boolean> {
  if (!el) return false;
  const target = el as SinkCapableElement;
  if (typeof target.setSinkId !== 'function') return false;
  try {
    await target.setSinkId(sinkId || 'default');
    return true;
  } catch {
    return false;
  }
}

export interface MicTestStartOptions {
  mode: NoiseSuppressionMode;
  deviceId?: string;
  speakerDeviceId?: string;
  monitorAudio: boolean;
  onLevel: (level01: number) => void;
  onOverload?: () => void;
}

/**
 * Self-contained local microphone test harness. Routes the selected microphone
 * through the active AI noise-suppression engine (Off / RNNoise / GTCRN /
 * DeepFilterNet3 Ultra) into a live RMS level meter and optional speaker
 * loopback so users can hear the noise reduction live before joining Meet.
 */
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
    if (opts.mode !== 'off') {
      const ns = await import('./noiseSuppression');
      if (ns.isNoiseSuppressionSupported()) {
        const pipeline = new ns.MicNoiseSuppressionPipeline({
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
        this.mode = 'off';
      }
    } else {
      track = await this.capturePlainTrack(opts.deviceId);
    }

    const stream = new MediaStream([track]);
    this.currentStream = stream;

    // Live RMS level meter via lightweight AnalyserNode.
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
          const v = (buf[i] - 128) / 128;
          sum += v * v;
        }
        const rms = Math.sqrt(sum / buf.length);
        // Amplify speech RMS into a responsive 0..1 bar curve.
        opts.onLevel(Math.min(1, rms * 3.8));
        this.rafId = window.setTimeout(tick, 60);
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
