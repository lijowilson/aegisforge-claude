import { describe, expect, it } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter } from 'react-router-dom';
import { RunsPage } from './RunsPage';
import { installFetch } from '../test/mockFetch';
import { makeRun, makeOverview } from '../test/fixtures';

function renderRuns() {
  return render(
    <MemoryRouter>
      <RunsPage />
    </MemoryRouter>,
  );
}

describe('RunsPage', () => {
  it('requests active runs first and switches to all runs', async () => {
    const overview = makeOverview();
    const { calls } = installFetch([{ path: '/api/v1/runs', body: { runs: overview.recent_runs } }]);
    const user = userEvent.setup();
    renderRuns();

    const table = await screen.findByTestId('runs-table');
    expect(within(table).getAllByRole('row')).toHaveLength(3);
    expect(calls[0].url).toBe('/api/v1/runs?active=true&limit=100');
    expect(screen.getByRole('tab', { name: 'Active' })).toHaveAttribute('aria-selected', 'true');

    await user.click(screen.getByRole('tab', { name: 'All' }));
    expect(screen.getByRole('tab', { name: 'All' })).toHaveAttribute('aria-selected', 'true');
    await screen.findByTestId('runs-table');
    const allCall = calls.find((c) => c.url === '/api/v1/runs?limit=100');
    expect(allCall).toBeDefined();
    expect(allCall!.method).toBe('GET');
  });

  it('shows an empty state when no active runs exist', async () => {
    installFetch([{ path: '/api/v1/runs', body: { runs: [] } }]);
    renderRuns();
    expect(await screen.findByText('No active runs')).toBeInTheDocument();
    expect(screen.getByText('Runs currently queued or executing appear here.')).toBeInTheDocument();
  });

  it('shows the run status and error code in the table', async () => {
    installFetch([
      {
        path: '/api/v1/runs',
        body: {
          runs: [
            makeRun({ status: 'failed', step: 'evaluating', error_code: 'policy_violation', issue_number: 5, issue_title: 'Bad change' }),
          ],
        },
      },
    ]);
    renderRuns();
    const table = await screen.findByTestId('runs-table');
    expect(within(table).getByText('Failed')).toBeInTheDocument();
    expect(within(table).getByText('policy_violation')).toBeInTheDocument();
    expect(within(table).getByText('#5')).toBeInTheDocument();
  });
});
