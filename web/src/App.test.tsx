import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import App from './App';
import { installFetch } from './test/mockFetch';
import { makeOverview, sampleAudit, makeRunDetail } from './test/fixtures';

describe('App', () => {
  it('shows the login page when there is no session, then signs in and signs out', async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, '', '/');
    const { calls } = installFetch([
      { path: '/api/v1/auth/session', status: 401, body: { authenticated: false } },
      { method: 'POST', path: '/api/v1/auth/login', body: { authenticated: true, username: 'admin', csrf_token: 'csrf-live', expires_at: '2030-01-01T00:00:00Z' } },
      { path: '/api/v1/overview', body: makeOverview() },
      { method: 'POST', path: '/api/v1/auth/logout', body: { ok: true } },
    ]);
    render(<App />);

    // Unauthenticated → redirected to the sign-in form.
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByText('Dashboard', { selector: '.page-title' })).not.toBeInTheDocument();

    await user.type(screen.getByLabelText('Username'), 'admin');
    await user.type(screen.getByLabelText('Password'), 'correct-password');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    // Authenticated → dashboard with sidebar shell.
    await screen.findByText('Dashboard', { selector: '.page-title' });
    expect(screen.getByText('Admin console')).toBeInTheDocument();
    expect(screen.getByText('Administrator')).toBeInTheDocument();
    expect(screen.getByTestId('active-run-card')).toBeInTheDocument();

    // Sign out sends the CSRF token and returns to the login page.
    await user.click(screen.getByRole('button', { name: 'Sign out' }));
    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeInTheDocument();
    const logoutCall = calls.find((c) => c.method === 'POST' && c.url === '/api/v1/auth/logout');
    expect(logoutCall?.headers['X-Aegis-CSRF']).toBe('csrf-live');
    const overviewCall = calls.find((c) => c.url === '/api/v1/overview');
    expect(overviewCall?.headers['X-Aegis-CSRF']).toBeUndefined();
  });

  it('restores an existing session from the HttpOnly cookie and renders the dashboard', async () => {
    window.history.replaceState({}, '', '/');
    installFetch([
      { path: '/api/v1/auth/session', body: { authenticated: true, auth_type: 'session', username: 'admin', csrf_token: 'csrf-restored' } },
      { path: '/api/v1/overview', body: makeOverview() },
    ]);
    render(<App />);
    await screen.findByText('Dashboard', { selector: '.page-title' });
    expect(screen.queryByRole('button', { name: 'Sign in' })).not.toBeInTheDocument();
  });

  it('navigates between dashboard, runs and a run detail view', async () => {
    const user = userEvent.setup();
    window.history.replaceState({}, '', '/');
    installFetch([
      { path: '/api/v1/auth/session', body: { authenticated: true, auth_type: 'session', username: 'admin', csrf_token: 'csrf-1' } },
      { path: '/api/v1/overview', body: makeOverview() },
      { path: '/api/v1/runs', body: { runs: [makeOverview().active_runs[0]] } },
      { path: /^\/api\/v1\/runs\/[^/]+$/, body: makeRunDetail() },
      { path: /^\/api\/v1\/runs\/[^/]+\/audit$/, body: { events: sampleAudit } },
    ]);
    render(<App />);
    await screen.findByText('Dashboard', { selector: '.page-title' });

    await user.click(screen.getByRole('link', { name: 'Runs' }));
    expect(await screen.findByText('Runs', { selector: '.page-title' })).toBeInTheDocument();

    const row = await screen.findByTestId('runs-table');
    await user.click(row.querySelector('tbody tr') as HTMLElement);
    expect(await screen.findByText(/fixture\/app #1 — Add a Multiply function/)).toBeInTheDocument();
    expect(screen.getByTestId('pipeline-card')).toBeInTheDocument();
  });
});
