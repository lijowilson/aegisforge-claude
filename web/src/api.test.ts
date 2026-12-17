import { describe, expect, it, vi } from 'vitest';
import {
  ApiError,
  apiFetch,
  fetchOverview,
  getCsrfToken,
  login,
  logout,
  setCsrfToken,
  setUnauthorizedHandler,
} from './api';
import { installFetch } from './test/mockFetch';

describe('apiFetch', () => {
  it('sends GET requests with same-origin credentials and no CSRF header', async () => {
    const { calls } = installFetch([{ path: '/api/v1/overview', body: { ok: true } }]);
    setCsrfToken('csrf-1');
    const result = await apiFetch<{ ok: boolean }>('/api/v1/overview');
    expect(result).toEqual({ ok: true });
    expect(calls).toHaveLength(1);
    expect(calls[0].method).toBe('GET');
    expect(calls[0].headers.Accept).toBe('application/json');
    expect(calls[0].headers['X-Aegis-CSRF']).toBeUndefined();
    const init = (globalThis.fetch as ReturnType<typeof vi.fn>).mock.calls[0][1] as RequestInit;
    expect(init.credentials).toBe('same-origin');
  });

  it('attaches the in-memory CSRF token and JSON body to mutating requests', async () => {
    const { calls, mock } = installFetch([{ method: 'POST', path: '/api/v1/repos', status: 201, body: { repo: { id: 1 } } }]);
    setCsrfToken('csrf-xyz');
    await apiFetch('/api/v1/repos', { method: 'POST', body: { full_name: 'acme/app' } });
    expect(calls[0].headers['X-Aegis-CSRF']).toBe('csrf-xyz');
    expect(calls[0].headers['Content-Type']).toBe('application/json');
    expect(calls[0].body).toEqual({ full_name: 'acme/app' });
    const init = mock.mock.calls[0][1] as RequestInit;
    expect(init.credentials).toBe('same-origin');
  });

  it('does not send a CSRF header when no token is held', async () => {
    const { calls } = installFetch([{ method: 'DELETE', path: '/api/v1/repos/1', body: { deleted: true } }]);
    await apiFetch('/api/v1/repos/1', { method: 'DELETE' });
    expect(calls[0].headers['X-Aegis-CSRF']).toBeUndefined();
  });

  it('throws ApiError with the server message and status', async () => {
    installFetch([{ method: 'PUT', path: '/api/v1/settings/model', status: 422, body: { error: 'an API key is required' } }]);
    await expect(apiFetch('/api/v1/settings/model', { method: 'PUT', body: {} })).rejects.toMatchObject({
      name: 'ApiError',
      status: 422,
      message: 'an API key is required',
    });
  });

  it('falls back to a generic message when the error body is not JSON', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('<html>bad gateway</html>', { status: 502 })),
    );
    try {
      await apiFetch('/api/v1/overview');
      expect.unreachable('should throw');
    } catch (err) {
      expect(err).toBeInstanceOf(ApiError);
      expect((err as ApiError).status).toBe(502);
      expect((err as ApiError).message).toContain('502');
    }
  });

  it('wraps network failures as ApiError status 0', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        throw new TypeError('Failed to fetch');
      }),
    );
    await expect(apiFetch('/api/v1/overview')).rejects.toMatchObject({ status: 0, message: expect.stringContaining('unreachable') });
  });

  it('invokes the unauthorized handler on 401 for protected endpoints only', async () => {
    const handler = vi.fn();
    setUnauthorizedHandler(handler);
    installFetch([
      { path: '/api/v1/overview', status: 401, body: { error: 'unauthorized' } },
      { method: 'POST', path: '/api/v1/auth/login', status: 401, body: { error: 'invalid username or password' } },
    ]);
    await expect(apiFetch('/api/v1/overview')).rejects.toMatchObject({ status: 401 });
    expect(handler).toHaveBeenCalledTimes(1);
    await expect(apiFetch('/api/v1/auth/login', { method: 'POST', body: {} })).rejects.toMatchObject({ status: 401 });
    expect(handler).toHaveBeenCalledTimes(1); // login failure is not treated as session loss
  });
});

describe('auth helpers', () => {
  it('login stores the CSRF token returned by the server', async () => {
    installFetch([
      {
        method: 'POST',
        path: '/api/v1/auth/login',
        body: { authenticated: true, username: 'admin', csrf_token: 'csrf-abc', expires_at: '2030-01-01T00:00:00Z' },
      },
    ]);
    const session = await login('admin', 'secret');
    expect(session.username).toBe('admin');
    expect(getCsrfToken()).toBe('csrf-abc');
  });

  it('logout sends the CSRF token and clears the stored token', async () => {
    const { calls } = installFetch([{ method: 'POST', path: '/api/v1/auth/logout', body: { ok: true } }]);
    setCsrfToken('csrf-abc');
    await logout();
    expect(calls[0].headers['X-Aegis-CSRF']).toBe('csrf-abc');
    expect(getCsrfToken()).toBeNull();
  });

  it('clears the CSRF token even if logout fails', async () => {
    installFetch([{ method: 'POST', path: '/api/v1/auth/logout', status: 500, body: { error: 'boom' } }]);
    setCsrfToken('csrf-abc');
    await expect(logout()).rejects.toBeInstanceOf(ApiError);
    expect(getCsrfToken()).toBeNull();
  });

  it('fetchOverview hits the overview endpoint', async () => {
    const { calls } = installFetch([{ path: '/api/v1/overview', body: { ok: 1 } }]);
    await fetchOverview();
    expect(calls[0].url).toBe('/api/v1/overview');
  });
});
