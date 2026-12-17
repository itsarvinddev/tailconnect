import { useEffect, useRef } from 'react';
import {
  type SessionSample,
  type SessionSampleInput,
  sessionSample,
} from '../../../lib/sessionDiagnostics';

const MAX_SESSION_SAMPLES = 16;
const SESSION_SAMPLE_INTERVAL_MS = 2000;

export function useSessionLog(roomId: string, input: SessionSampleInput) {
  const samples = useRef<SessionSample[]>([]);
  const latest = useRef(input);
  latest.current = input;
  useEffect(() => {
    samples.current = [];
    if (!roomId) return;
    const record = () => {
      samples.current.push(sessionSample(latest.current));
      if (samples.current.length > MAX_SESSION_SAMPLES) samples.current.shift();
    };
    record();
    const timer = window.setInterval(record, SESSION_SAMPLE_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [roomId]);
  return () => [...samples.current, sessionSample(latest.current)];
}
