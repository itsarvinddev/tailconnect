import { useEffect, useRef } from 'react';
import {
  type SessionSample,
  type SessionSampleInput,
  sessionSample,
} from '../../../lib/sessionDiagnostics';

// Reuse measurements already collected by WebRTC and native capture.
// No second polling loop against the peer, no media or persistent storage.
export function useSessionLog(roomId: string, input: SessionSampleInput) {
  const samples = useRef<SessionSample[]>([]);
  const latest = useRef(input);
  latest.current = input;
  useEffect(() => {
    samples.current = [];
    if (!roomId) return;
    const record = () => {
      samples.current.push(sessionSample(latest.current));
      if (samples.current.length > 16) samples.current.shift();
    };
    record();
    const timer = window.setInterval(record, 2000);
    return () => window.clearInterval(timer);
  }, [roomId]);
  return () => [...samples.current, sessionSample(latest.current)];
}
