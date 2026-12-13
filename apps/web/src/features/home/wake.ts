import { useEffect, useState } from 'react';
import { resolveApiPath } from '../../lib/remoteTarget';
import type { WakeTarget } from './computers';

// Discovery probes LAN metadata on other computers. Refresh when peers go
// offline, not on every host health poll.
export function useWakeTargets(offlineIds: string) {
  const [targets, setTargets] = useState<WakeTarget[]>([]);
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const requestKey = offlineIds ? `${offlineIds}:${attempt}` : '';
  useEffect(() => {
    setTargets([]);
    setFailed(false);
    if (!requestKey) return;
    const controller = new AbortController();
    fetch(resolveApiPath('/api/wake/targets'), { signal: controller.signal })
      .then(async (response) => {
        if (!response.ok) throw new Error();
        const { targets } = await response.json();
        if (!controller.signal.aborted) setTargets(targets ?? []);
      })
      .catch(() => {
        if (!controller.signal.aborted) setFailed(true);
      });
    return () => controller.abort();
  }, [requestKey]);
  return { targets, failed, retry: () => setAttempt((n) => n + 1) };
}

export async function wakeComputer(target: WakeTarget): Promise<string> {
  const response = await fetch(resolveApiPath('/api/wake'), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(
      target.id
        ? { peer: target.id }
        : target.mac
          ? { mac: target.mac }
          : { peer: target.dns || target.name },
    ),
  });
  const result = await response.json().catch(() => null);
  if (!response.ok || !result?.via) throw new Error(result?.error);
  return result.via;
}
