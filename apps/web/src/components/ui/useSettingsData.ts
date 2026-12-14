import { useCallback, useEffect, useRef, useState } from 'react';

/** Keep the last good value during refresh, and ignore stale or unmounted requests. */
export function useSettingsData<T>(read: () => Promise<T>) {
  const [value, setValue] = useState<T>();
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);
  const generation = useRef(0);
  const refresh = useCallback(async () => {
    const request = ++generation.current;
    setLoading(true);
    setFailed(false);
    try {
      const next = await read();
      if (generation.current === request) setValue(next);
    } catch {
      if (generation.current === request) setFailed(true);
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
  return { value, setValue, loading, failed, refresh };
}
