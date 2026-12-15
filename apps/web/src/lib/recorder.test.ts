import { afterEach, describe, expect, test } from 'bun:test';
import {
  buildRecordingFilename,
  formatRecordingDuration,
  pickRecordingMimeType,
  SessionRecorder,
} from './recorder';

describe('local WebM session recorder helpers', () => {
  test('selects the best supported WebM codec in preference order', () => {
    expect(pickRecordingMimeType((m) => m === 'video/webm;codecs=vp9,opus')).toBe(
      'video/webm;codecs=vp9,opus',
    );
    expect(pickRecordingMimeType((m) => m === 'video/webm;codecs=vp8,opus')).toBe(
      'video/webm;codecs=vp8,opus',
    );
    expect(pickRecordingMimeType((m) => m === 'video/webm')).toBe('video/webm');
    expect(pickRecordingMimeType(() => false)).toBe('');
  });

  test('formats recording elapsed duration cleanly for minutes and hours', () => {
    expect(formatRecordingDuration(0)).toBe('00:00');
    expect(formatRecordingDuration(7)).toBe('00:07');
    expect(formatRecordingDuration(125)).toBe('02:05');
    expect(formatRecordingDuration(3661)).toBe('1:01:01');
    expect(formatRecordingDuration(-5)).toBe('00:00');
  });

  test('builds safe filenames with sanitized room slugs and timestamps', () => {
    const fixed = new Date(2026, 11, 10, 9, 5, 42);
    expect(buildRecordingFilename('Design Review / Q4!', fixed)).toBe(
      'tailconnect-design-review-q4-20261210-090542.webm',
    );
    expect(buildRecordingFilename('   ', fixed)).toBe('tailconnect-session-20261210-090542.webm');
  });
});

describe('SessionRecorder lifecycle', () => {
  const origMediaRecorder = globalThis.MediaRecorder;
  const origMediaStream = globalThis.MediaStream;
  const origWindow = globalThis.window;

  afterEach(() => {
    globalThis.MediaRecorder = origMediaRecorder;
    globalThis.MediaStream = origMediaStream;
    globalThis.window = origWindow;
  });

  test('records video chunks and emits a valid WebM Blob on stop', async () => {
    let emittedChunk: Blob | null = null;
    class FakeMediaRecorder {
      static isTypeSupported(mime: string) {
        return mime === 'video/webm;codecs=vp8,opus';
      }
      state: 'inactive' | 'recording' = 'inactive';
      mimeType: string;
      ondataavailable: ((ev: { data: Blob }) => void) | null = null;
      onstop: (() => void) | null = null;
      onerror: (() => void) | null = null;
      constructor(_stream: MediaStream, opts?: { mimeType?: string }) {
        this.mimeType = opts?.mimeType ?? 'video/webm';
      }
      start() {
        this.state = 'recording';
        emittedChunk = new Blob([new Uint8Array([0x1a, 0x45, 0xdf, 0xa3])], {
          type: this.mimeType,
        });
        this.ondataavailable?.({ data: emittedChunk });
      }
      stop() {
        this.state = 'inactive';
        this.onstop?.();
      }
    }

    class FakeMediaStream {
      private tracks: MediaStreamTrack[];
      constructor(tracks: MediaStreamTrack[] = []) {
        this.tracks = tracks;
      }
      getVideoTracks() {
        return this.tracks.filter((t) => t.kind === 'video');
      }
      getAudioTracks() {
        return this.tracks.filter((t) => t.kind === 'audio');
      }
    }

    globalThis.MediaRecorder = FakeMediaRecorder as unknown as typeof MediaRecorder;
    globalThis.MediaStream = FakeMediaStream as unknown as typeof MediaStream;
    globalThis.window = {
      setInterval: () => 1,
      clearInterval: () => {},
    } as unknown as Window & typeof globalThis;

    const fakeVideoTrack = {
      kind: 'video',
      readyState: 'live',
      addEventListener: () => {},
      removeEventListener: () => {},
    } as unknown as MediaStreamTrack;
    const fakeStream = new FakeMediaStream([fakeVideoTrack]) as unknown as MediaStream;

    const ticks: number[] = [];
    const rec = new SessionRecorder();
    rec.start({
      videoStream: fakeStream,
      roomTitle: 'Support Call',
      onTick: (s) => ticks.push(s),
    });

    expect(rec.isRecording()).toBe(true);
    expect(ticks).toEqual([0]);

    const result = await rec.stop();
    expect(rec.isRecording()).toBe(false);
    expect(result).not.toBeNull();
    expect(result?.mimeType).toBe('video/webm;codecs=vp8,opus');
    expect(result?.sizeBytes).toBe(4);
    expect(result?.filename).toMatch(/^tailconnect-support-call-\d{8}-\d{6}\.webm$/);
    expect(emittedChunk).not.toBeNull();
  });
});
