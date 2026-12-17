import { describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SettingsPage } from './SettingsPage';
import { installFetch, type MockRoute } from '../test/mockFetch';
import { sampleModelView, sampleRepos } from '../test/fixtures';
import { setCsrfToken } from '../api';

function baseRoutes(extra: MockRoute[] = []): MockRoute[] {
  return [
    { path: '/api/v1/repos', body: sampleRepos },
    { path: '/api/v1/settings/model', body: sampleModelView },
    ...extra,
  ];
}

async function renderSettings(extra: MockRoute[] = []) {
  setCsrfToken('csrf-test');
  const installed = installFetch(baseRoutes(extra));
  render(<SettingsPage />);
  await screen.findByTestId('repos-table');
  await screen.findByTestId('model-settings-card');
  await waitFor(() => expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe('openrouter'));
  return installed;
}

describe('SettingsPage repositories', () => {
  it('lists configured repositories with trigger labels, branches and status', async () => {
    await renderSettings();
    const table = screen.getByTestId('repos-table');
    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(3); // header + 2 repos
    expect(within(table).getByText('fixture/app')).toBeInTheDocument();
    expect(within(table).getByText('af-bot')).toBeInTheDocument();
    expect(within(table).getByText('develop')).toBeInTheDocument();
    expect(within(table).getByText('Enabled')).toBeInTheDocument();
    expect(within(table).getByText('Disabled')).toBeInTheDocument();
  });

  it('adds a repository with the CSRF header and reloads the list', async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettings([
      {
        method: 'POST',
        path: '/api/v1/repos',
        status: 201,
        body: { repo: { id: 3, full_name: 'acme/new-service', enabled: true, trigger_label: 'af', default_branch: 'trunk', created_at: '', updated_at: '' } },
      },
    ]);
    await user.type(screen.getByLabelText('Repository'), 'acme/new-service');
    await user.type(screen.getByLabelText('Trigger label'), 'af');
    await user.type(screen.getByLabelText('Default branch'), 'trunk');
    await user.click(screen.getByRole('button', { name: 'Add repository' }));

    const post = calls.find((c) => c.method === 'POST' && c.url === '/api/v1/repos');
    expect(post).toBeDefined();
    expect(post!.body).toEqual({ full_name: 'acme/new-service', trigger_label: 'af', default_branch: 'trunk' });
    expect(post!.headers['X-Aegis-CSRF']).toBe('csrf-test');
    expect(await screen.findByRole('status')).toHaveTextContent('Added acme/new-service');
    // Reloaded the list after adding.
    expect(calls.filter((c) => c.method === 'GET' && c.url === '/api/v1/repos').length).toBeGreaterThanOrEqual(2);
    // Form was cleared.
    expect((screen.getByLabelText('Repository') as HTMLInputElement).value).toBe('');
  });

  it('validates repository format client-side before calling the API', async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettings();
    await user.type(screen.getByLabelText('Repository'), 'not-a-repo');
    await user.click(screen.getByRole('button', { name: 'Add repository' }));
    expect(screen.getByRole('alert')).toHaveTextContent('owner/name form');
    expect(calls.some((c) => c.method === 'POST')).toBe(false);
  });

  it('shows the server error when adding a duplicate repository', async () => {
    const user = userEvent.setup();
    await renderSettings([
      { method: 'POST', path: '/api/v1/repos', status: 409, body: { error: 'repository already exists in the allowlist' } },
    ]);
    await user.type(screen.getByLabelText('Repository'), 'fixture/app');
    await user.click(screen.getByRole('button', { name: 'Add repository' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('repository already exists in the allowlist');
  });

  it('disables and enables a repository via PATCH', async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettings([
      {
        method: 'PATCH',
        path: '/api/v1/repos/2',
        body: { repo: { id: 2, full_name: 'acme/service-a', enabled: true, trigger_label: 'af-bot', default_branch: 'develop', created_at: '', updated_at: '' } },
      },
    ]);
    const table = screen.getByTestId('repos-table');
    const row = within(table).getByText('acme/service-a').closest('tr') as HTMLElement;
    await user.click(within(row).getByRole('button', { name: 'Enable' }));
    const patch = calls.find((c) => c.method === 'PATCH');
    expect(patch?.url).toBe('/api/v1/repos/2');
    expect(patch?.body).toEqual({ enabled: true });
    expect(patch?.headers['X-Aegis-CSRF']).toBe('csrf-test');
    expect(await screen.findByRole('status')).toHaveTextContent('acme/service-a is now enabled.');
  });

  it('deletes a repository after confirmation and respects cancel', async () => {
    const user = userEvent.setup();
    const { calls } = await renderSettings([{ method: 'DELETE', path: '/api/v1/repos/1', body: { deleted: true } }]);
    const table = screen.getByTestId('repos-table');
    const row = within(table).getByText('fixture/app').closest('tr') as HTMLElement;

    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValueOnce(false);
    await user.click(within(row).getByRole('button', { name: 'Delete' }));
    expect(confirmSpy).toHaveBeenCalled();
    expect(calls.some((c) => c.method === 'DELETE')).toBe(false);

    confirmSpy.mockReturnValueOnce(true);
    await user.click(within(row).getByRole('button', { name: 'Delete' }));
    const del = calls.find((c) => c.method === 'DELETE');
    expect(del?.url).toBe('/api/v1/repos/1');
    expect(del?.headers['X-Aegis-CSRF']).toBe('csrf-test');
    expect(await screen.findByRole('status')).toHaveTextContent('Removed fixture/app.');
  });

  it('shows the conflict message when a repository with history cannot be deleted', async () => {
    const user = userEvent.setup();
    await renderSettings([
      { method: 'DELETE', path: '/api/v1/repos/1', status: 409, body: { error: 'repository has existing tasks; disable it instead of deleting' } },
    ]);
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    const table = screen.getByTestId('repos-table');
    const row = within(table).getByText('fixture/app').closest('tr') as HTMLElement;
    await user.click(within(row).getByRole('button', { name: 'Delete' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('disable it instead');
  });
});

describe('SettingsPage model token and provider', () => {
  it('never displays the stored API key, only that one is configured', async () => {
    await renderSettings();
    const keyInput = screen.getByLabelText('API token') as HTMLInputElement;
    expect(keyInput.type).toBe('password');
    expect(keyInput.value).toBe('');
    expect(keyInput.placeholder).toContain('Configured');
    expect(keyInput.placeholder).toContain('9f2a');
    expect(screen.getByText('from environment')).toBeInTheDocument();
    const select = screen.getByLabelText('Provider') as HTMLSelectElement;
    expect(Array.from(select.options).map((o) => o.value)).toEqual(['openrouter', 'openai']);
    expect((screen.getByLabelText('Architect model') as HTMLInputElement).value).toBe('anthropic/claude-opus-5-5');
    expect((screen.getByLabelText('Developer model') as HTMLInputElement).value).toBe('anthropic/claude-sonnet-5-5');
  });

  it('saves provider and models without re-sending the key when left blank', async () => {
    const user = userEvent.setup();
    const updated = { ...sampleModelView, provider: 'openai', base_url: 'https://api.openai.com/v1', source: 'database', updated_at: '2026-12-18T10:00:00Z', updated_by: 'admin:admin' };
    const { calls } = await renderSettings([{ method: 'PUT', path: '/api/v1/settings/model', body: updated }]);

    await user.selectOptions(screen.getByLabelText('Provider'), 'openai');
    const baseUrl = screen.getByLabelText('Base URL') as HTMLInputElement;
    await user.clear(baseUrl);
    await user.type(baseUrl, 'https://api.openai.com/v1');
    const devModel = screen.getByLabelText('Developer model') as HTMLInputElement;
    await user.clear(devModel);
    await user.type(devModel, 'openai/gpt-x');
    await user.click(screen.getByRole('button', { name: 'Save model settings' }));

    const put = calls.find((c) => c.method === 'PUT');
    expect(put).toBeDefined();
    expect(put!.body).toEqual({
      provider: 'openai',
      base_url: 'https://api.openai.com/v1',
      models: {
        architect: 'anthropic/claude-opus-5-5',
        developer: 'openai/gpt-x',
        qa: 'anthropic/claude-haiku-5-5',
      },
    });
    expect(put!.body as Record<string, unknown>).not.toHaveProperty('api_key');
    expect(put!.headers['X-Aegis-CSRF']).toBe('csrf-test');
    expect(await screen.findByRole('status')).toHaveTextContent('Model settings saved');
    expect(screen.getByText('saved in database')).toBeInTheDocument();
    expect(screen.getByText(/Last saved/)).toHaveTextContent('admin:admin');
  });

  it('sends a rotated key once, clears the field and never renders it afterwards', async () => {
    const user = userEvent.setup();
    const updated = { ...sampleModelView, source: 'database', api_key_last4: '5678', updated_at: '2026-12-18T10:00:00Z' };
    const { calls } = await renderSettings([{ method: 'PUT', path: '/api/v1/settings/model', body: updated }]);

    const secret = 'sk-rotated-secret-12345678';
    await user.type(screen.getByLabelText('API token'), secret);
    await user.click(screen.getByRole('button', { name: 'Save model settings' }));

    const put = calls.find((c) => c.method === 'PUT');
    expect((put!.body as Record<string, unknown>).api_key).toBe(secret);
    expect(await screen.findByRole('status')).toHaveTextContent('Model settings saved');
    const keyInput = screen.getByLabelText('API token') as HTMLInputElement;
    expect(keyInput.value).toBe('');
    expect(keyInput.placeholder).toContain('5678');
    expect(document.body.textContent).not.toContain(secret);
  });

  it('shows validation errors returned by the server and keeps the form usable', async () => {
    const user = userEvent.setup();
    await renderSettings([
      { method: 'PUT', path: '/api/v1/settings/model', status: 422, body: { error: 'an API key is required for provider openrouter' } },
    ]);
    const devModel = screen.getByLabelText('Developer model') as HTMLInputElement;
    await user.clear(devModel);
    await user.type(devModel, 'm/dev');
    await user.click(screen.getByRole('button', { name: 'Save model settings' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('an API key is required for provider openrouter');
    expect(screen.getByRole('button', { name: 'Save model settings' })).toBeEnabled();
  });
});
