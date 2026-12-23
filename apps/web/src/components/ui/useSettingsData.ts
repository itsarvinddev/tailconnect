import { type SetStateAction, useCallback, useEffect, useRef, useState } from 'react';

export function useSettingsData<T>(read: () => Promise<T>) {
  const [value, setData] = useState<T>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const generation = useRef(0);
  const invalidatePendingReads = useCallback(() => {
    generation.current++;
  }, []);
  const setValue = useCallback(
    (next: SetStateAction<T | undefined>) => {
      invalidatePendingReads();
      setLoading(false);
      setError(null);
      setData(next);
    },
    [invalidatePendingReads],
  );
  const refresh = useCallback(async () => {
    const request = ++generation.current;
    setLoading(true);
    setError(null);
    try {
      const next = await read();
      if (generation.current === request) setData(next);
    } catch (err) {
      if (generation.current === request) setError(err ?? true);
    } finally {
      if (generation.current === request) setLoading(false);
    }
  }, [read]);
  const poll = useCallback(async () => {
    const request = ++generation.current;
    try {
      const next = await read();
      if (generation.current === request) {
        setData(next);
        setError(null);
      }
    } catch {}
    if (generation.current === request) setLoading(false);
  }, [read]);
  useEffect(() => {
    void refresh();
    return invalidatePendingReads;
  }, [refresh, invalidatePendingReads]);
  return { value, setValue, loading, failed: error !== null, error, refresh, poll };
}
