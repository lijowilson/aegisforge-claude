import { useCallback, useEffect, useRef, useState } from 'react';

export interface PollingResult<T> {
  data: T | null;
  error: string | null;
  loading: boolean;
  refresh: () => void;
}

/**
 * Loads data immediately and then re-fetches every `intervalMs` while
 * `enabled` is true (skipped while the tab is hidden). Errors keep the last
 * successful data visible so a transient blip does not blank the page.
 */
export function usePolling<T>(
  fetcher: (signal: AbortSignal) => Promise<T>,
  intervalMs: number,
  enabled = true,
  deps: unknown[] = [],
): PollingResult<T> {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const fetchRef = useRef(fetcher);
  fetchRef.current = fetcher;

  const load = useCallback(async (signal: AbortSignal, quiet: boolean) => {
    if (!quiet) setLoading(true);
    try {
      const result = await fetchRef.current(signal);
      setData(result);
      setError(null);
    } catch (err) {
      if ((err as Error).name === 'AbortError') return;
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      if (!quiet) setLoading(false);
    }
  }, []);

  useEffect(() => {
    if (!enabled) return;
    const controller = new AbortController();
    void load(controller.signal, false);
    const id = window.setInterval(() => {
      if (document.hidden) return;
      void load(controller.signal, true);
    }, intervalMs);
    return () => {
      controller.abort();
      window.clearInterval(id);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, intervalMs, load, ...deps]);

  const refresh = useCallback(() => {
    void load(new AbortController().signal, true);
  }, [load]);

  return { data, error, loading, refresh };
}
