import { type SetStateAction, useCallback, useEffect, useRef, useState } from 'react';

/** Keep the last good value during refresh, and ignore stale or unmounted requests. */
export function useSettingsData<T>(read: () => Promise<T>) {
  const [value, setData] = useState<T>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const generation = useRef(0);
  // A completed edit takes precedence over a poll that started before it.
  const setValue = useCallback((next: SetStateAction<T | undefined>) => {
    generation.current++;
    setLoading(false);
    setError(null);
    setData(next);
  }, []);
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
  useEffect(() => {
    void refresh();
    return () => {
      generation.current++;
    };
  }, [refresh]);
  return { value, setValue, loading, failed: error !== null, error, refresh };
}
