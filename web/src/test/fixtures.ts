import type {
  AuditEvent,
  ModelSettingsView,
  Overview,
  ReposResponse,
  RunDetail,
  RunListItem,
} from '../types';

export function makeRun(over: Partial<RunListItem> = {}): RunListItem {
  return {
    id: '11111111-2222-3333-4444-555555555555',
    task_id: '22222222-3333-4444-5555-666666666666',
    status: 'running',
    step: 'developing',
    attempt: 1,
    repo: 'fixture/app',
    issue_number: 1,
    issue_title: 'Add a Multiply function to package calc',
    issue_url: 'https://github.example/fixture/app/issues/1',
    requested_by: 'alice',
    base_ref: 'main',
    task_status: 'running',
    spend_usd: 0.0613,
    budget_usd: 1.0,
    model_calls: 4,
    max_model_calls: 40,
    prompt_tokens: 1200,
    completion_tokens: 300,
    qa_iterations: 0,
    branch_name: null,
    pr_number: null,
    pr_url: null,
    head_sha: null,
    error_code: null,
    error_message: null,
    started_at: new Date(Date.now() - 45_000).toISOString(),
    finished_at: null,
    created_at: new Date(Date.now() - 50_000).toISOString(),
    ...over,
  };
}

export function makeOverview(over: Partial<Overview> = {}): Overview {
  const today = new Date().toISOString().slice(0, 10);
  return {
    generated_at: new Date().toISOString(),
    github_mode: 'real',
    model_provider: 'openrouter',
    counts: {
      tasks_by_status: [
        { status: 'queued', count: 1 },
        { status: 'pr_opened', count: 3 },
        { status: 'failed', count: 1 },
      ],
      runs_by_status: [
        { status: 'running', count: 1 },
        { status: 'succeeded', count: 3 },
        { status: 'failed', count: 1 },
      ],
    },
    today: {
      day: today,
      runs_started: 2,
      runs_succeeded: 1,
      runs_failed: 0,
      model_calls: 8,
      tool_calls: 12,
      spend_usd: 0.42,
      daily_budget_usd: 25,
      budget_remaining_usd: 24.58,
    },
    active_runs: [makeRun()],
    recent_runs: [
      makeRun(),
      makeRun({
        id: 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee',
        status: 'succeeded',
        step: 'publishing',
        issue_number: 2,
        issue_title: 'Completed task',
        pr_number: 9,
        pr_url: 'https://github.example/fixture/app/pull/9',
        qa_iterations: 1,
        started_at: new Date(Date.now() - 600_000).toISOString(),
        finished_at: new Date(Date.now() - 540_000).toISOString(),
      }),
    ],
    daily: Array.from({ length: 14 }, (_, i) => {
      const d = new Date();
      d.setUTCDate(d.getUTCDate() - (13 - i));
      return {
        day: d.toISOString().slice(0, 10),
        runs_started: i === 13 ? 2 : 0,
        runs_succeeded: i === 13 ? 1 : 0,
        runs_failed: 0,
        model_calls: i === 13 ? 8 : 0,
        tool_calls: i === 13 ? 12 : 0,
        spend_usd: i === 13 ? 0.42 : 0,
      };
    }),
    roles: [
      { role: 'architect', model_calls: 2, prompt_tokens: 900, completion_tokens: 300, cost_usd: 0.1, avg_duration_ms: 2100, tool_calls: 3, tool_denials: 0 },
      { role: 'developer', model_calls: 4, prompt_tokens: 2400, completion_tokens: 700, cost_usd: 0.26, avg_duration_ms: 3500, tool_calls: 6, tool_denials: 1 },
      { role: 'qa', model_calls: 2, prompt_tokens: 800, completion_tokens: 200, cost_usd: 0.06, avg_duration_ms: 1400, tool_calls: 3, tool_denials: 0 },
    ],
    tools: [
      { tool: 'read_file', calls: 5, denied: 0 },
      { tool: 'write_file', calls: 2, denied: 0 },
      { tool: 'run_command', calls: 3, denied: 0 },
      { tool: 'delete_file', calls: 0, denied: 1 },
    ],
    ...over,
  };
}

export function makeRunDetail(over: Partial<RunDetail> = {}): RunDetail {
  const run = makeRun({
    status: 'succeeded',
    step: 'publishing',
    branch_name: 'aegisforge/issue-1-11111111',
    model_calls: 8,
    qa_iterations: 1,
    spend_usd: 0.0613,
    finished_at: new Date(Date.now() - 20_000).toISOString(),
  });
  return {
    run: {
      id: run.id,
      task_id: run.task_id,
      attempt: 1,
      status: run.status,
      step: run.step,
      base_sha: '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53',
      sandbox_id: run.id,
      branch_name: run.branch_name,
      budget_usd: run.budget_usd,
      spent_usd: run.spend_usd,
      max_model_calls: run.max_model_calls,
      model_calls: run.model_calls,
      prompt_tokens: 4100,
      completion_tokens: 1200,
      qa_iterations: run.qa_iterations,
      error_code: null,
      error_message: null,
      started_at: run.started_at,
      finished_at: run.finished_at,
      created_at: run.created_at,
    },
    task: {
      id: run.task_id,
      repo: run.repo,
      issue_number: run.issue_number,
      issue_title: run.issue_title,
      issue_url: run.issue_url,
      requested_by: 'demo-human',
      source: 'manual',
      base_ref: 'main',
      base_sha: '88d5bea90ed18e6ea3b66ec97b5c64ee1c3e3f53',
      status: 'pr_opened',
      status_reason: '',
      pr_number: 101,
      pr_url: 'https://github.example/fixture/app/pull/101',
      head_sha: '1049f54372a781035d2b65d3708e6deb29d3c311',
      created_at: run.created_at,
      updated_at: run.created_at,
    },
    artifacts: [
      {
        kind: 'plan',
        iteration: 0,
        created_at: new Date().toISOString(),
        content: {
          summary: 'Add Multiply to package calc with tests.',
          approach: '1. Append Multiply to calc.go.\n2. Add table-driven tests.',
          acceptance_criteria: ['Multiply is exported', 'Tests pass'],
          planned_files: ['calc/calc.go', 'calc/calc_test.go'],
          test_plan: ['go test ./...'],
          risk: 'low',
        },
      },
      {
        kind: 'developer_result',
        iteration: 1,
        created_at: new Date().toISOString(),
        content: { summary: 'Implemented Multiply and tests.', files_changed: ['calc/calc.go', 'calc/calc_test.go'], notes: 'go test passes.' },
      },
      {
        kind: 'qa_report',
        iteration: 1,
        created_at: new Date().toISOString(),
        content: {
          verdict: 'pass',
          summary: 'All checks pass, tests green.',
          checks: [{ name: 'go test ./... passes', status: 'pass', details: 'exit code 0' }],
          findings: [],
          tests_run: [{ argv: ['go', 'test', './...'], exit_code: 0, summary: 'ok example.com/fixture/calc' }],
        },
      },
      {
        kind: 'policy_report',
        iteration: 0,
        created_at: new Date().toISOString(),
        content: {
          report: {
            passed: true,
            violations: [],
            files_changed: 2,
            lines_changed: 23,
            files: ['calc/calc.go (modified)', 'calc/calc_test.go (modified)'],
          },
          changes: [
            { path: 'calc/calc.go', status: 'modified', size: 312, added_lines: 3, deleted_lines: 0 },
            { path: 'calc/calc_test.go', status: 'modified', size: 690, added_lines: 20, deleted_lines: 0 },
          ],
        },
      },
      {
        kind: 'pr',
        iteration: 0,
        created_at: new Date().toISOString(),
        content: {
          number: 101,
          url: 'https://github.example/fixture/app/pull/101',
          head_sha: '1049f54372a781035d2b65d3708e6deb29d3c311',
          branch: 'aegisforge/issue-1-11111111',
        },
      },
    ],
    agent_activity: {
      model_calls_by_role: [
        { role: 'architect', model_calls: 2, prompt_tokens: 900, completion_tokens: 300, cost_usd: 0.01, avg_duration_ms: 800, tool_calls: 3, tool_denials: 0 },
        { role: 'developer', model_calls: 4, prompt_tokens: 2400, completion_tokens: 700, cost_usd: 0.04, avg_duration_ms: 1200, tool_calls: 5, tool_denials: 0 },
        { role: 'qa', model_calls: 2, prompt_tokens: 800, completion_tokens: 200, cost_usd: 0.01, avg_duration_ms: 700, tool_calls: 2, tool_denials: 1 },
      ],
      recent_tools: [
        {
          id: 12,
          role: 'qa',
          tool: 'run_command',
          arguments: { argv: ['go', 'test', './...'], timeout_seconds: 90 },
          ok: true,
          exit_code: 0,
          duration_ms: 420,
          output_bytes: 48,
          created_at: new Date().toISOString(),
        },
        {
          id: 11,
          role: 'developer',
          tool: 'write_file',
          arguments: { path: 'calc/calc.go', content: '…' },
          ok: true,
          duration_ms: 9,
          output_bytes: 22,
          created_at: new Date().toISOString(),
        },
        {
          id: 10,
          role: 'qa',
          tool: 'run_command',
          arguments: { argv: ['bash', '-c', 'id'] },
          ok: false,
          error_code: 'command_not_allowed',
          duration_ms: 1,
          output_bytes: 0,
          created_at: new Date().toISOString(),
        },
      ],
    },
    ...over,
  };
}

export const sampleAudit: AuditEvent[] = [
  { id: 1, actor: 'human:demo-human', action: 'task.created', payload: { repo: 'fixture/app', issue: 1 }, created_at: new Date().toISOString() },
  { id: 2, actor: 'system', action: 'run.started', payload: {}, created_at: new Date().toISOString() },
  { id: 3, actor: 'agent:architect', action: 'plan.created', payload: { risk: 'low' }, created_at: new Date().toISOString() },
  { id: 4, actor: 'agent:qa', action: 'qa.reviewed', payload: { verdict: 'pass' }, created_at: new Date().toISOString() },
  { id: 5, actor: 'system', action: 'policy.evaluated', payload: { passed: true }, created_at: new Date().toISOString() },
  { id: 6, actor: 'system', action: 'pr.opened', payload: { pr_number: 101 }, created_at: new Date().toISOString() },
  { id: 7, actor: 'system', action: 'run.succeeded', payload: { pr_url: 'https://github.example/fixture/app/pull/101' }, created_at: new Date().toISOString() },
];

export const sampleRepos: ReposResponse = {
  github_mode: 'real',
  default_trigger_label: 'aegisforge',
  repos: [
    { id: 1, full_name: 'fixture/app', enabled: true, trigger_label: 'aegisforge', default_branch: 'main', created_at: new Date().toISOString(), updated_at: new Date().toISOString() },
    { id: 2, full_name: 'acme/service-a', enabled: false, trigger_label: 'af-bot', default_branch: 'develop', created_at: new Date().toISOString(), updated_at: new Date().toISOString() },
  ],
};

export const sampleModelView: ModelSettingsView = {
  provider: 'openrouter',
  base_url: 'https://openrouter.ai/api/v1',
  models: {
    architect: 'anthropic/claude-opus-5-5',
    developer: 'anthropic/claude-sonnet-5-5',
    qa: 'anthropic/claude-haiku-5-5',
  },
  api_key_configured: true,
  api_key_last4: '9f2a',
  source: 'environment',
  available_providers: ['openrouter', 'openai'],
};
