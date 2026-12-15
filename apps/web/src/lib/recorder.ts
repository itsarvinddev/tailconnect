export interface RecorderStartOptions {
  /** Primary video stream (host preview or viewer remote screen). */
  videoStream: MediaStream;
  /** Optional extra audio streams to mix in (local Meet mic, remote Meet peers). */
  extraAudioStreams?: Array<MediaStream | null | undefined>;
  /** Human room title used to build a clean local filename. */
  roomTitle?: string;
  /** Fires once per second while recording with elapsed seconds. */
  onTick?: (elapsedSeconds: number) => void;
  /** Fires if the underlying video track ends unexpectedly mid-recording. */
  onAutoStop?: (result: RecordingResult) => void;
}

export interface RecordingResult {
  blob: Blob;
  filename: string;
  mimeType: string;
  durationSec: number;
  sizeBytes: number;
}

export const PREFERRED_WEBM_MIMES = [
  'video/webm;codecs=vp9,opus',
  'video/webm;codecs=vp8,opus',
  'video/webm;codecs=h264,opus',
  'video/webm',
] as const;

/** Checks whether the browser supports local MediaRecorder capture. */
export function isSessionRecordingSupported(): boolean {
  return typeof MediaRecorder !== 'undefined';
}

/** Selects the highest-quality WebM MIME type supported by this browser. */
export function pickRecordingMimeType(
  isTypeSupported: (mime: string) => boolean = (m) =>
    typeof MediaRecorder !== 'undefined' && typeof MediaRecorder.isTypeSupported === 'function'
      ? MediaRecorder.isTypeSupported(m)
      : false,
): string {
  for (const candidate of PREFERRED_WEBM_MIMES) {
    if (isTypeSupported(candidate)) {
      return candidate;
    }
  }
  return '';
}

/** Formats elapsed recording seconds as `MM:SS` or `H:MM:SS`. */
export function formatRecordingDuration(totalSeconds: number): string {
  const safe = Math.max(0, Math.floor(Number.isFinite(totalSeconds) ? totalSeconds : 0));
  const hrs = Math.floor(safe / 3600);
  const mins = Math.floor((safe % 3600) / 60);
  const secs = safe % 60;
  const mm = String(mins).padStart(2, '0');
  const ss = String(secs).padStart(2, '0');
  return hrs > 0 ? `${hrs}:${mm}:${ss}` : `${mm}:${ss}`;
}

/** Builds a filesystem-safe local `.webm` filename with UTC timestamp. */
export function buildRecordingFilename(roomTitle?: string, now = new Date()): string {
  const slug = (roomTitle ?? 'session')
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 32);
  const pad = (n: number) => String(n).padStart(2, '0');
  const stamp = [
    now.getFullYear(),
    pad(now.getMonth() + 1),
    pad(now.getDate()),
    '-',
    pad(now.getHours()),
    pad(now.getMinutes()),
    pad(now.getSeconds()),
  ].join('');
  return `tailconnect-${slug || 'session'}-${stamp}.webm`;
}

/** Triggers a standard browser file download for a completed local recording Blob. */
export function triggerRecordingDownload(result: RecordingResult): void {
  if (typeof document === 'undefined' || typeof URL === 'undefined' || !URL.createObjectURL) {
    return;
  }
  const url = URL.createObjectURL(result.blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = result.filename;
  a.style.display = 'none';
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

/**
 * 100% local in-browser WebM session recorder. Combines the live screen video
 * track with a Web Audio mix of desktop audio, local Meet microphone, and
 * active remote Meet voices — zero bytes are ever uploaded to a server.
 */
export class SessionRecorder {
  private recorder: MediaRecorder | null = null;
  private audioCtx: AudioContext | null = null;
  private chunks: Blob[] = [];
  private startedAtMs = 0;
  private tickTimer: number | null = null;
  private roomTitle = 'session';
  private mimeType = 'video/webm';
  private videoTrack: MediaStreamTrack | null = null;
  private onTrackEnded: (() => void) | null = null;
  private stopping: Promise<RecordingResult | null> | null = null;

  isRecording(): boolean {
    return this.recorder !== null && this.recorder.state === 'recording';
  }

  start(opts: RecorderStartOptions): void {
    if (!isSessionRecordingSupported()) {
      throw new Error('Local WebM recording is not supported in this browser.');
    }
    if (this.recorder) {
      throw new Error('A recording is already active.');
    }
    const videoTrack = opts.videoStream.getVideoTracks()[0];
    if (!videoTrack || videoTrack.readyState === 'ended') {
      throw new Error('No active video stream to record.');
    }

    const composedTracks: MediaStreamTrack[] = [videoTrack];

    // Collect all live audio tracks (remote desktop audio + local/remote Meet voices).
    const audioStreams: MediaStream[] = [];
    if (opts.videoStream.getAudioTracks().some((t) => t.readyState === 'live')) {
      audioStreams.push(opts.videoStream);
    }
    for (const extra of opts.extraAudioStreams ?? []) {
      if (extra?.getAudioTracks().some((t) => t.readyState === 'live')) {
        audioStreams.push(extra);
      }
    }

    if (audioStreams.length === 1) {
      const onlyTrack = audioStreams[0].getAudioTracks().find((t) => t.readyState === 'live');
      if (onlyTrack) {
        composedTracks.push(onlyTrack);
      }
    } else if (audioStreams.length > 1 && typeof window !== 'undefined' && window.AudioContext) {
      try {
        const ctx = new window.AudioContext();
        const dest = ctx.createMediaStreamDestination();
        for (const stream of audioStreams) {
          const liveAudioOnly = new MediaStream(
            stream.getAudioTracks().filter((t) => t.readyState === 'live'),
          );
          if (liveAudioOnly.getAudioTracks().length === 0) continue;
          const src = ctx.createMediaStreamSource(liveAudioOnly);
          src.connect(dest);
        }
        const mixedTrack = dest.stream.getAudioTracks()[0];
        if (mixedTrack) {
          composedTracks.push(mixedTrack);
          this.audioCtx = ctx;
        } else {
          void ctx.close().catch(() => {});
        }
      } catch {
        // Fallback: attach first live audio track if Web Audio mixer fails.
        const firstTrack = audioStreams[0].getAudioTracks().find((t) => t.readyState === 'live');
        if (firstTrack) {
          composedTracks.push(firstTrack);
        }
      }
    }

    const composedStream = new MediaStream(composedTracks);
    const chosenMime = pickRecordingMimeType();
    const recorder = chosenMime
      ? new MediaRecorder(composedStream, {
          mimeType: chosenMime,
          videoBitsPerSecond: 2_500_000,
        })
      : new MediaRecorder(composedStream);

    this.chunks = [];
    this.roomTitle = opts.roomTitle ?? 'session';
    this.mimeType = chosenMime || recorder.mimeType || 'video/webm';
    this.startedAtMs = Date.now();
    this.recorder = recorder;
    this.videoTrack = videoTrack;

    recorder.ondataavailable = (ev) => {
      if (ev.data && ev.data.size > 0) {
        this.chunks.push(ev.data);
      }
    };

    const handleEnded = () => {
      void this.stop().then((res) => {
        if (res) {
          opts.onAutoStop?.(res);
        }
      });
    };
    this.onTrackEnded = handleEnded;
    videoTrack.addEventListener?.('ended', handleEnded);

    recorder.start(1000);
    opts.onTick?.(0);
    this.tickTimer = window.setInterval(() => {
      const elapsed = Math.max(0, Math.floor((Date.now() - this.startedAtMs) / 1000));
      opts.onTick?.(elapsed);
    }, 500);
  }

  stop(): Promise<RecordingResult | null> {
    if (this.stopping) return this.stopping;
    const rec = this.recorder;
    if (!rec) {
      this.cleanup();
      return Promise.resolve(null);
    }

    this.stopping = new Promise<RecordingResult | null>((resolve) => {
      const finalize = () => {
        const durationSec = Math.max(1, Math.round((Date.now() - this.startedAtMs) / 1000));
        const blob = new Blob(this.chunks, { type: this.mimeType });
        const result: RecordingResult = {
          blob,
          filename: buildRecordingFilename(this.roomTitle),
          mimeType: this.mimeType,
          durationSec,
          sizeBytes: blob.size,
        };
        this.cleanup();
        resolve(result);
      };

      if (rec.state === 'inactive') {
        finalize();
        return;
      }
      rec.onstop = finalize;
      rec.onerror = finalize;
      try {
        rec.stop();
      } catch {
        finalize();
      }
    });

    return this.stopping;
  }

  private cleanup(): void {
    if (this.tickTimer !== null) {
      window.clearInterval(this.tickTimer);
      this.tickTimer = null;
    }
    if (this.videoTrack && this.onTrackEnded) {
      this.videoTrack.removeEventListener?.('ended', this.onTrackEnded);
    }
    this.videoTrack = null;
    this.onTrackEnded = null;
    this.recorder = null;
    this.chunks = [];
    this.stopping = null;
    if (this.audioCtx) {
      void this.audioCtx.close().catch(() => {});
      this.audioCtx = null;
    }
  }
}
