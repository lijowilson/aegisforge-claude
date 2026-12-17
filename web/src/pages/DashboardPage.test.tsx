import { describe, expect, it } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { DashboardPage } from './DashboardPage';
import { installFetch } from '../test/mockFetch';
import { makeOverview } from '../test/fixtures';

function renderPage() {
  return render(
    <MemoryRouter initialEntries={['/']}>
      <Routes>
        <Route path="/" element={<DashboardPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

function statValue(label: string): string {
  const labelEl = screen.getByText(label, { selector: '.stat-label' });
  const card = labelEl.closest('.stat-card') as HTMLElement;
  return card.querySelector('.stat-value')?.textContent ?? '';
}

describe('DashboardPage', () => {
  it('shows live counts, budget and active run pipeline stage', async () => {
    installFetch([{ path: '/api/v1/overview', body: makeOverview() }]);
    renderPage();

    await screen.findByText('Dashboard', { selector: '.page-title' });
    expect(statValue('Active runs')).toBe('1');
    expect(statValue('PRs opened')).toBe('3');
    expect(statValue('Failed tasks')).toBe('1');
    expect(statValue('Spend today')).toBe('$0.42');
    expect(statValue('Model calls today')).toBe('8');
    expect(statValue('Tool calls today')).toBe('12');
    expect(screen.getByText(/of \$25\.00 daily budget/)).toBeInTheDocument();
    expect(screen.getByText(/GitHub mode:/)).toHaveTextContent('real');
    expect(screen.getByText(/model provider:/)).toHaveTextContent('openrouter');

    const card = screen.getByTestId('active-run-card');
    expect(within(card).getByText('fixture/app')).toBeInTheDocument();
    expect(within(card).getByText(/#1 — Add a Multiply function/)).toBeInTheDocument();
    expect(card.querySelector('[data-step="sandbox"]')).toHaveClass('done');
    expect(card.querySelector('[data-step="planning"]')).toHaveClass('done');
    expect(card.querySelector('[data-step="developing"]')).toHaveClass('active');
    expect(card.querySelector('[data-step="reviewing"]')).toHaveClass('pending');
    expect(card.querySelector('[data-step="evaluating"]')).toHaveClass('pending');
    expect(card.querySelector('[data-step="publishing"]')).toHaveClass('pending');
    expect(within(card).getByText('Developing')).toBeInTheDocument();
  });

  it('renders all dashboard charts and the per-role activity table', async () => {
    installFetch([{ path: '/api/v1/overview', body: makeOverview() }]);
    renderPage();
    await screen.findByTestId('daily-trend-chart');

    expect(screen.getByText('Runs & spend — last 14 days')).toBeInTheDocument();
    expect(screen.getByTestId('role-activity-chart')).toBeInTheDocument();
    expect(screen.getByTestId('tool-usage-chart')).toBeInTheDocument();

    const statusChart = screen.getByTestId('task-status-chart');
    expect(within(statusChart).getByText('5')).toBeInTheDocument(); // total tasks in the donut centre
    expect(within(statusChart).getByText('PR opened')).toBeInTheDocument();
    expect(within(statusChart).getByText('Queued')).toBeInTheDocument();

    const roleTable = screen.getByTestId('role-table');
    const devRow = within(roleTable).getByText('developer').closest('tr') as HTMLElement;
    expect(within(devRow).getByText('(1 denied)')).toBeInTheDocument();
    expect(within(roleTable).getByText('architect')).toBeInTheDocument();
    expect(within(roleTable).getByText('qa')).toBeInTheDocument();
  });

  it('shows recent runs with PR links', async () => {
    installFetch([{ path: '/api/v1/overview', body: makeOverview() }]);
    renderPage();
    const table = await screen.findByTestId('runs-table');
    const rows = within(table).getAllByRole('row');
    expect(rows).toHaveLength(3); // header + 2 runs
    const prLink = within(table).getByRole('link', { name: '#9 ↗' });
    expect(prLink).toHaveAttribute('href', 'https://github.example/fixture/app/pull/9');
    expect(within(table).getByText('Succeeded')).toBeInTheDocument();
    expect(within(table).getByText('Running')).toBeInTheDocument();
  });

  it('shows friendly empty states when there is no activity', async () => {
    installFetch([
      {
        path: '/api/v1/overview',
        body: makeOverview({
          active_runs: [],
          recent_runs: [],
          counts: { tasks_by_status: [], runs_by_status: [] },
          roles: [],
          tools: [],
        }),
      },
    ]);
    renderPage();
    await screen.findByText('Nothing in progress');
    expect(screen.getByTestId('task-status-empty')).toHaveTextContent('No tasks yet');
    expect(screen.getByTestId('tool-usage-empty')).toHaveTextContent('No tool calls yet');
    expect(screen.getByText('No runs found')).toBeInTheDocument();
    expect(statValue('Active runs')).toBe('0');
  });

  it('shows an actionable error card when the overview cannot be loaded', async () => {
    installFetch([{ path: '/api/v1/overview', status: 500, body: { error: 'database is down' } }]);
    renderPage();
    expect(await screen.findByText('Dashboard unavailable')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('database is down');
  });
});
