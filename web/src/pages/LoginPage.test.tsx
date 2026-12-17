import { describe, expect, it, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { LoginPage } from './LoginPage';
import { installFetch } from '../test/mockFetch';
import { getCsrfToken } from '../api';

describe('LoginPage', () => {
  it('renders the sign-in form', () => {
    render(<LoginPage onLoggedIn={() => {}} />);
    expect(screen.getByText('AegisForge Admin')).toBeInTheDocument();
    expect(screen.getByLabelText('Username')).toBeInTheDocument();
    expect(screen.getByLabelText('Password')).toHaveAttribute('type', 'password');
    expect(screen.getByRole('button', { name: 'Sign in' })).toBeInTheDocument();
  });

  it('validates that both fields are filled before calling the API', async () => {
    const user = userEvent.setup();
    const { mock } = installFetch([]);
    render(<LoginPage onLoggedIn={() => {}} />);
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Enter both username and password.');
    expect(mock).not.toHaveBeenCalled();
  });

  it('signs in, stores the CSRF token and notifies the parent', async () => {
    const user = userEvent.setup();
    const onLoggedIn = vi.fn();
    const { calls } = installFetch([
      {
        method: 'POST',
        path: '/api/v1/auth/login',
        body: { authenticated: true, username: 'admin', csrf_token: 'csrf-abc', expires_at: '2030-01-01T00:00:00Z' },
      },
    ]);
    render(<LoginPage onLoggedIn={onLoggedIn} />);
    await user.type(screen.getByLabelText('Username'), 'admin');
    await user.type(screen.getByLabelText('Password'), 'correct-password');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('button', { name: 'Sign in' })).toBeEnabled();
    expect(calls).toHaveLength(1);
    expect(calls[0].method).toBe('POST');
    expect(calls[0].body).toEqual({ username: 'admin', password: 'correct-password' });
    expect(getCsrfToken()).toBe('csrf-abc');
    expect(onLoggedIn).toHaveBeenCalledWith(expect.objectContaining({ username: 'admin', csrf_token: 'csrf-abc' }));
  });

  it('shows the server error and does not authenticate on failure', async () => {
    const user = userEvent.setup();
    const onLoggedIn = vi.fn();
    installFetch([{ method: 'POST', path: '/api/v1/auth/login', status: 401, body: { error: 'invalid username or password' } }]);
    render(<LoginPage onLoggedIn={onLoggedIn} />);
    await user.type(screen.getByLabelText('Username'), 'admin');
    await user.type(screen.getByLabelText('Password'), 'wrong');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid username or password');
    expect(onLoggedIn).not.toHaveBeenCalled();
    expect(getCsrfToken()).toBeNull();
  });

  it('shows the rate-limit message on 429', async () => {
    const user = userEvent.setup();
    installFetch([
      { method: 'POST', path: '/api/v1/auth/login', status: 429, body: { error: 'too many failed login attempts; try again later' } },
    ]);
    render(<LoginPage onLoggedIn={() => {}} />);
    await user.type(screen.getByLabelText('Username'), 'admin');
    await user.type(screen.getByLabelText('Password'), 'wrong');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('too many failed login attempts');
  });
});
