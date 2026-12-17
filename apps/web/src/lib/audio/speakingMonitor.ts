import { useEffect, useRef, useState } from 'react';

const SPEAKING_RMS_THRESHOLD = 0.035;
const SAMPLE_INTERVAL_MS = 140;
const FFT_SIZE = 256;

interface MonitorEntry {
  stream: MediaStream;
  source: MediaStreamAudioSourceNode;
  analyser: AnalyserNode;
  listeners: Set<(speaking: boolean) => void>;
  lastSpeaking: boolean;
}

/**
 * Shared singleton Web Audio speaking detector.
 *
 * Replaces O(P) per-tile AudioContext instances (which quickly exceed browser
 * hardware audio thread caps of ~6 per tab on 6-peer Meet calls) with ONE
 * lazily created, reference-counted AudioContext, ONE shared 140ms timer, and
 * ONE reusable Uint8Array scratch buffer. Automatically closes the AudioContext
 * and stops the timer the instant the last subscriber unmounts.
 */
export class SharedSpeakingMonitor {
  private ctx: AudioContext | null = null;
  private entries = new Map<MediaStream, MonitorEntry>();
  private timerId: ReturnType<typeof setInterval> | null = null;
  private scratch = new Uint8Array(FFT_SIZE / 2);

  /** Exposed for diagnostics and tests. */
  get activeStreamCount(): number {
    return this.entries.size;
  }

  /** Exposed for diagnostics and tests. */
  get hasAudioContext(): boolean {
    return this.ctx !== null;
  }

  subscribe(stream: MediaStream, listener: (speaking: boolean) => void): () => void {
    const AudioCtx = typeof window !== 'undefined' ? window.AudioContext : globalThis.AudioContext;
    if (!AudioCtx || stream.getAudioTracks().length === 0) {
      listener(false);
      return () => {};
    }

    let entry = this.entries.get(stream);
    if (!entry) {
      try {
        if (!this.ctx) {
          this.ctx = new AudioCtx();
        }
        const source = this.ctx.createMediaStreamSource(stream);
        const analyser = this.ctx.createAnalyser();
        analyser.fftSize = FFT_SIZE;
        source.connect(analyser);
        entry = {
          stream,
          source,
          analyser,
          listeners: new Set(),
          lastSpeaking: false,
        };
        this.entries.set(stream, entry);
      } catch {
        listener(false);
        return () => {};
      }
    }

    entry.listeners.add(listener);
    listener(entry.lastSpeaking);
    this.ensureTimer();

    return () => {
      const cur = this.entries.get(stream);
      if (!cur) return;
      cur.listeners.delete(listener);
      if (cur.listeners.size === 0) {
        try {
          cur.source.disconnect();
        } catch {
          // ignore already-disconnected node
        }
        this.entries.delete(stream);
        if (this.entries.size === 0) {
          this.teardown();
        }
      }
    };
  }

  /** Samples all active streams in one pass using a single scratch buffer. */
  sampleOnce(): void {
    for (const entry of this.entries.values()) {
      const bins = entry.analyser.frequencyBinCount;
      if (this.scratch.length < bins) {
        this.scratch = new Uint8Array(bins);
      }
      const view = this.scratch.subarray(0, bins);
      entry.analyser.getByteTimeDomainData(view);

      let sum = 0;
      for (let i = 0; i < bins; i++) {
        const v = (view[i] - 128) / 128;
        sum += v * v;
      }
      const speaking = Math.sqrt(sum / bins) > SPEAKING_RMS_THRESHOLD;
      if (speaking !== entry.lastSpeaking) {
        entry.lastSpeaking = speaking;
        for (const fn of entry.listeners) {
          fn(speaking);
        }
      }
    }
  }

  private ensureTimer(): void {
    if (this.timerId !== null || this.entries.size === 0) return;
    this.timerId = setInterval(() => this.sampleOnce(), SAMPLE_INTERVAL_MS);
  }

  private teardown(): void {
    if (this.timerId !== null) {
      clearInterval(this.timerId);
      this.timerId = null;
    }
    if (this.ctx) {
      const closing = this.ctx;
      this.ctx = null;
      void closing.close().catch(() => {});
    }
  }
}

export const sharedSpeakingMonitor = new SharedSpeakingMonitor();

/**
 * React hook subscribing to the shared singleton speaking monitor so 6+ Meet
 * tiles (across drawer + spotlight/grid stage) share ONE AudioContext.
 */
export function useSpeakingIndicator(
  stream: MediaStream | null,
  enabled: boolean,
  onSpeakingChange?: (speaking: boolean) => void,
): boolean {
  const [speaking, setSpeaking] = useState(false);
  // Keep callback in a ref so parent re-renders with fresh closures never
  // unsubscribe and recreate the shared AudioContext / CoreAudio IO unit.
  const onSpeakingChangeRef = useRef(onSpeakingChange);
  onSpeakingChangeRef.current = onSpeakingChange;

  useEffect(() => {
    if (!stream || !enabled || stream.getAudioTracks().length === 0) {
      setSpeaking(false);
      onSpeakingChangeRef.current?.(false);
      return;
    }
    return sharedSpeakingMonitor.subscribe(stream, (active) => {
      setSpeaking(active);
      onSpeakingChangeRef.current?.(active);
    });
  }, [stream, enabled]);

  return speaking;
}
