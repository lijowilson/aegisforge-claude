import { vi } from 'vitest';

export interface MockRoute {
  method?: string;
  path: string | RegExp;
  status?: number;
  body?: unknown;
}

export interface RecordedCall {
  url: string;
  method: string;
  headers: Record<string, string>;
  body?: unknown;
}

/**
 * Installs a scripted `fetch` that matches method + path (ignoring the query
 * string) and records every call for assertions (headers, JSON body, ...).
 */
export function installFetch(routes: MockRoute[]): { calls: RecordedCall[]; mock: ReturnType<typeof vi.fn> } {
  const calls: RecordedCall[] = [];
  const mock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method ?? 'GET').toUpperCase();
    const headers = (init?.headers ?? {}) as Record<string, string>;
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
    calls.push({ url, method, headers, body });
    const base = url.split('?')[0];
    const route = routes.find((r) => {
      const rm = (r.method ?? 'GET').toUpperCase();
      if (rm !== method) return false;
      return typeof r.path === 'string' ? base === r.path : r.path.test(base);
    });
    if (!route) {
      return new Response(JSON.stringify({ error: `no mock route for ${method} ${base}` }), {
        status: 404,
        headers: { 'Content-Type': 'application/json' },
      });
    }
    return new Response(JSON.stringify(route.body ?? {}), {
      status: route.status ?? 200,
      headers: { 'Content-Type': 'application/json' },
    });
  });
  vi.stubGlobal('fetch', mock);
  return { calls, mock };
}
