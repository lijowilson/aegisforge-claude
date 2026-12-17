import { describe, expect, it } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { RunDetailPage } from './RunDetailPage';
import { installFetch, type MockRoute } from '../test/mockFetch';
import { makeRunDetail, sampleAudit } from '../test/fixtures';

function renderRun(detailRoutes: MockRoute[] = []) {
  installFetch(
    detailRoutes.length > 0
      ? detailRoutes
      : [
          { path: '/api/v1/runs/run-1', body: makeRunDetail() },
          { path: '/api/v1/runs/run-1/audit', body: { events: sampleAudit } },
        ],
  );
  return render(
    <MemoryRouter initialEntries={['/runs/run-1']}>
      <Routes>
        <Route path="/runs/:id" element={<RunDetailPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('RunDetailPage', () => {
  it('shows the completed pipeline, artifacts, PR and audit trail for a successful run', async () => {
    renderRun();
    await screen.findByText(/fixture\/app #1 — Add a Multiply function/);

    expect(screen.getByText('Succeeded')).toBeInTheDocument();
    const pipeline = screen.getByTestId('pipeline-card');
    const nodes = pipeline.querySelectorAll('.pipeline-node');
    expect(nodes).toHaveLength(6);
    nodes.forEach((n) => expect(n).toHaveClass('done'));
    expect(within(pipeline).getByText('QA ×1')).toBeInTheDocument();
    expect(within(pipeline).getByText(/Completed — pull request opened for human review/)).toBeInTheDocument();

    // Agent activity cards.
    const roles = screen.getByTestId('role-cards');
    expect(within(roles).getByText('architect')).toBeInTheDocument();
    expect(within(roles).getByText('developer')).toBeInTheDocument();
    expect(within(roles).getByText('qa')).toBeInTheDocument();
    const qaCard = within(roles).getByText('qa').closest('.role-card') as HTMLElement;
    expect(within(qaCard).getAllByText('2')).toHaveLength(2); // model calls + tool calls
    expect(within(qaCard).getByText(/tool calls · 1 denied/)).toBeInTheDocument();

    // Tool calls table.
    const tools = screen.getByTestId('tools-table');
    expect(within(tools).getAllByText('run_command')).toHaveLength(2);
    expect(within(tools).getByText('write_file')).toBeInTheDocument();
    expect(within(tools).getByText('command_not_allowed')).toBeInTheDocument();
    expect(within(tools).getByText('ok · exit 0')).toBeInTheDocument();
    expect(within(tools).getByText(/calc\/calc\.go/)).toBeInTheDocument();

    // Artifacts.
    const plan = screen.getByTestId('plan-card');
    expect(within(plan).getByText('Add Multiply to package calc with tests.')).toBeInTheDocument();
    expect(within(plan).getByText('Multiply is exported')).toBeInTheDocument();
    expect(within(plan).getByText('risk: low')).toBeInTheDocument();

    const dev = screen.getByTestId('developer-card');
    expect(within(dev).getByText('Implemented Multiply and tests.')).toBeInTheDocument();

    const qa = screen.getByTestId('qa-card');
    expect(within(qa).getByText('PASS')).toBeInTheDocument();
    expect(within(qa).getByText('All checks pass, tests green.')).toBeInTheDocument();
    expect(within(qa).getByText('go test ./...')).toBeInTheDocument();
    expect(within(qa).getByText('ok example.com/fixture/calc')).toBeInTheDocument();

    const policy = screen.getByTestId('policy-card');
    expect(within(policy).getByText('PASSED')).toBeInTheDocument();
    expect(within(policy).getByText('calc/calc.go')).toBeInTheDocument();

    const pr = screen.getByTestId('pr-card');
    const prLink = within(pr).getByRole('link', { name: /Open PR #101 on GitHub/ });
    expect(prLink).toHaveAttribute('href', 'https://github.example/fixture/app/pull/101');
    expect(within(pr).getByText(/never merges, approves, auto-merges or deploys/)).toBeInTheDocument();
    expect(within(pr).getByText('needs-human-review')).toBeInTheDocument();

    // Audit timeline.
    const timeline = screen.getByTestId('audit-timeline');
    expect(within(timeline).getAllByRole('listitem')).toHaveLength(7);
    expect(within(timeline).getByText('plan.created')).toBeInTheDocument();
    expect(within(timeline).getByText('pr.opened')).toBeInTheDocument();
    expect(within(timeline).getByText('human · demo-human')).toBeInTheDocument();
    expect(screen.getByText('7 events')).toBeInTheDocument();
  });

  it('shows a failed run with the failed stage, error banner and no PR', async () => {
    const failedDetail = makeRunDetail();
    failedDetail.run = { ...failedDetail.run, status: 'failed', step: 'reviewing', error_code: 'qa_failed', error_message: 'QA rejected the change: Tests fail.' };
    failedDetail.task = { ...failedDetail.task!, pr_number: null, pr_url: null, head_sha: null, status: 'failed' };
    failedDetail.artifacts = failedDetail.artifacts
      .filter((a) => a.kind !== 'pr' && a.kind !== 'policy_report')
      .map((a) =>
        a.kind === 'qa_report'
          ? {
              ...a,
              content: {
                verdict: 'fail',
                summary: 'Tests fail after the change.',
                checks: [{ name: 'go test ./...', status: 'fail', details: 'exit code 1' }],
                findings: ['Multiply is missing from calc.go'],
                tests_run: [{ argv: ['go', 'test', './...'], exit_code: 1, summary: 'exit status 1' }],
              },
            }
          : a,
      );
    failedDetail.agent_activity = { ...failedDetail.agent_activity, recent_tools: [] };
    renderRun([
      { path: '/api/v1/runs/run-1', body: failedDetail },
      { path: '/api/v1/runs/run-1/audit', body: { events: sampleAudit.slice(0, 4) } },
    ]);

    await screen.findByText(/fixture\/app #1 — Add a Multiply function/);
    expect(screen.getByText('Failed')).toBeInTheDocument();
    const banner = screen.getByTestId('run-error');
    expect(banner).toHaveTextContent('qa_failed');
    expect(banner).toHaveTextContent('QA rejected the change: Tests fail.');

    const pipeline = screen.getByTestId('pipeline-card');
    expect(pipeline.querySelector('[data-step="developing"]')).toHaveClass('done');
    expect(pipeline.querySelector('[data-step="reviewing"]')).toHaveClass('failed');
    expect(pipeline.querySelector('[data-step="evaluating"]')).toHaveClass('pending');
    expect(pipeline.querySelector('[data-step="publishing"]')).toHaveClass('pending');

    const qa = screen.getByTestId('qa-card');
    expect(within(qa).getByText('FAIL')).toBeInTheDocument();
    expect(within(qa).getByText('Multiply is missing from calc.go')).toBeInTheDocument();
    expect(within(qa).getByText('Tests fail after the change.')).toBeInTheDocument();

    const pr = screen.getByTestId('pr-card');
    expect(within(pr).getByText('No pull request yet')).toBeInTheDocument();
    expect(pr).toHaveTextContent('QA rejected the change: Tests fail.');

    expect(screen.queryByTestId('tools-table')).not.toBeInTheDocument();
    expect(screen.getByText('No tool calls yet')).toBeInTheDocument();
  });

  it('shows a queued/active run with the current step highlighted', async () => {
    const active = makeRunDetail();
    active.run = { ...active.run, status: 'running', step: 'planning', finished_at: null, qa_iterations: 0, branch_name: null };
    active.task = { ...active.task!, pr_number: null, pr_url: null, head_sha: null };
    active.artifacts = [];
    active.agent_activity = { model_calls_by_role: [], recent_tools: [] };
    renderRun([
      { path: '/api/v1/runs/run-1', body: active },
      { path: '/api/v1/runs/run-1/audit', body: { events: [] } },
    ]);
    await screen.findByText(/fixture\/app #1 — Add a Multiply function/);
    const pipeline = screen.getByTestId('pipeline-card');
    expect(pipeline.querySelector('[data-step="sandbox"]')).toHaveClass('done');
    expect(pipeline.querySelector('[data-step="planning"]')).toHaveClass('active');
    expect(within(pipeline).getByText(/Running: Plan — Architect/)).toBeInTheDocument();
    expect(within(screen.getByTestId('plan-card')).getByText('Waiting for the plan')).toBeInTheDocument();
    expect(within(screen.getByTestId('qa-card')).getByText('Waiting for QA')).toBeInTheDocument();
    expect(within(screen.getByTestId('pr-card')).getByText('No pull request yet')).toBeInTheDocument();
    expect(within(screen.getByTestId('audit-timeline')).getByText('No audit events yet')).toBeInTheDocument();
  });

  it('shows an error card when the run does not exist', async () => {
    renderRun([
      { path: '/api/v1/runs/run-1', status: 404, body: { error: 'run not found' } },
      { path: '/api/v1/runs/run-1/audit', status: 404, body: { error: 'run not found' } },
    ]);
    expect(await screen.findByText('Run unavailable')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('run not found');
  });
});
