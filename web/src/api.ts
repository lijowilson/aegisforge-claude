import type {
  AuditEvent,
  ModelSettingsView,
  Overview,
  Repo,
  ReposResponse,
  RunDetail,
  RunListItem,
  SessionInfo,
  UpdateModelPayload,
} from './types';

/** Error thrown for non-2xx API responses; `message` is safe to display. */
export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

// The CSRF token lives only in memory (never localStorage) and is attached to
// every state-changing request. The session itself is an HttpOnly cookie the
// browser sends automatically with same-origin requests.
let csrfToken: string | null = null;
let unauthorizedHandler: (() => void) | null = null;

export function setCsrfToken(token: string | null): void {
  csrfToken = token;
}

export function getCsrfToken(): string | null {
  return csrfToken;
}

/** Register a callback invoked when an authenticated API call gets a 401. */
export function setUnauthorizedHandler(fn: (() => void) | null): void {
  unauthorizedHandler = fn;
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  body?: unknown;
  signal?: AbortSignal;
}

export async function apiFetch<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const method = opts.method ?? 'GET';
  const headers: Record<string, string> = { Accept: 'application/json' };
  if (opts.body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }
  if (method !== 'GET' && csrfToken) {
    headers['X-Aegis-CSRF'] = csrfToken;
  }
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      headers,
      credentials: 'same-origin',
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal: opts.signal,
    });
  } catch (err) {
    if ((err as Error).name === 'AbortError') throw err;
    throw new ApiError('Network error: the control plane is unreachable.', 0);
  }
  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!res.ok) {
    const message =
      (data && typeof data === 'object' && 'error' in data && typeof (data as { error: unknown }).error === 'string'
        ? (data as { error: string }).error
        : null) ?? `Request failed with status ${res.status}`;
    if (res.status === 401 && !path.startsWith('/api/v1/auth/') && unauthorizedHandler) {
      unauthorizedHandler();
    }
    throw new ApiError(message, res.status);
  }
  return data as T;
}

export async function login(username: string, password: string): Promise<SessionInfo> {
  const session = await apiFetch<SessionInfo>('/api/v1/auth/login', {
    method: 'POST',
    body: { username, password },
  });
  setCsrfToken(session.csrf_token ?? null);
  return session;
}

export async function logout(): Promise<void> {
  try {
    await apiFetch<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST' });
  } finally {
    setCsrfToken(null);
  }
}

export async function fetchSession(): Promise<SessionInfo> {
  const session = await apiFetch<SessionInfo>('/api/v1/auth/session');
  setCsrfToken(session.csrf_token ?? null);
  return session;
}

export function fetchOverview(): Promise<Overview> {
  return apiFetch<Overview>('/api/v1/overview');
}

export function fetchRuns(opts: { active?: boolean; limit?: number } = {}): Promise<{ runs: RunListItem[] }> {
  const params = new URLSearchParams();
  if (opts.active) params.set('active', 'true');
  if (opts.limit) params.set('limit', String(opts.limit));
  const qs = params.toString();
  return apiFetch<{ runs: RunListItem[] }>(`/api/v1/runs${qs ? `?${qs}` : ''}`);
}

export function fetchRun(id: string): Promise<RunDetail> {
  return apiFetch<RunDetail>(`/api/v1/runs/${encodeURIComponent(id)}`);
}

export function fetchAudit(id: string): Promise<{ events: AuditEvent[] }> {
  return apiFetch<{ events: AuditEvent[] }>(`/api/v1/runs/${encodeURIComponent(id)}/audit`);
}

export function fetchRepos(): Promise<ReposResponse> {
  return apiFetch<ReposResponse>('/api/v1/repos');
}

export function createRepo(body: { full_name: string; trigger_label?: string; default_branch?: string }): Promise<{ repo: Repo }> {
  return apiFetch<{ repo: Repo }>('/api/v1/repos', { method: 'POST', body });
}

export function updateRepo(id: number, body: { enabled?: boolean; trigger_label?: string; default_branch?: string }): Promise<{ repo: Repo }> {
  return apiFetch<{ repo: Repo }>(`/api/v1/repos/${id}`, { method: 'PATCH', body });
}

export function deleteRepo(id: number): Promise<{ deleted: boolean }> {
  return apiFetch<{ deleted: boolean }>(`/api/v1/repos/${id}`, { method: 'DELETE' });
}

export function fetchModelSettings(): Promise<ModelSettingsView> {
  return apiFetch<ModelSettingsView>('/api/v1/settings/model');
}

export function updateModelSettings(payload: UpdateModelPayload): Promise<ModelSettingsView> {
  return apiFetch<ModelSettingsView>('/api/v1/settings/model', { method: 'PUT', body: payload });
}
