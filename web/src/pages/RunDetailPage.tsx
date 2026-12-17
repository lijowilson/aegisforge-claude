import { Link, useParams } from 'react-router-dom';
import { fetchAudit, fetchRun } from '../api';
import { usePolling } from '../hooks';
import type {
  Artifact,
  DeveloperResultContent,
  PlanContent,
  PolicyReportContent,
  PRContent,
  QAReportContent,
  RoleStats,
} from '../types';
import {
  elapsedSeconds,
  formatDateTime,
  formatDuration,
  formatTime,
  formatTokens,
  formatUSD,
  roleTone,
  safeStringify,
  shortSha,
  stepLabel,
} from '../format';
import { Badge, LivePill, StatusBadge } from '../components/StatusBadge';
import { PipelineDiagram } from '../components/PipelineDiagram';
import { describeProgress } from '../pipeline';
import { AuditTimeline } from '../components/AuditTimeline';
import { StatCard } from '../components/StatCard';

function findArtifact<T>(artifacts: Artifact[], kind: string): { content: T; iteration: number } | undefined {
  const a = artifacts.find((x) => x.kind === kind);
  if (!a || a.content == null) return undefined;
  return { content: a.content as T, iteration: a.iteration };
}

function findAllArtifacts<T>(artifacts: Artifact[], kind: string): { content: T; iteration: number }[] {
  return artifacts
    .filter((x) => x.kind === kind && x.content != null)
    .sort((a, b) => a.iteration - b.iteration)
    .map((a) => ({ content: a.content as T, iteration: a.iteration }));
}

function PlanSection({ plan }: { plan?: { content: PlanContent } }) {
  return (
    <div className="card" data-testid="plan-card">
      <div className="card-head">
        <div>
          <div className="card-title">Architect plan</div>
          <div className="card-sub">Produced by the Architect agent before any code is written</div>
        </div>
        {plan ? <Badge tone={plan.content.risk === 'high' ? 'danger' : plan.content.risk === 'medium' ? 'warn' : 'success'}>risk: {plan.content.risk}</Badge> : null}
      </div>
      {!plan ? (
        <div className="empty">
          <strong>Waiting for the plan</strong>
          The Architect agent will explore the repository and record its plan here.
        </div>
      ) : (
        <>
          <p style={{ fontSize: 14, fontWeight: 550 }}>{plan.content.summary}</p>
          <div className="mono-block" style={{ marginTop: 12 }}>
            {plan.content.approach}
          </div>
          <div className="form-row" style={{ marginTop: 14, alignItems: 'flex-start' }}>
            <div style={{ flex: '1 1 260px' }}>
              <div className="kv-label" style={{ marginBottom: 6 }}>
                Acceptance criteria
              </div>
              <ul style={{ margin: 0, paddingLeft: 18, color: 'var(--muted)', fontSize: 13 }}>
                {(plan.content.acceptance_criteria ?? []).map((c, i) => (
                  <li key={i}>{c}</li>
                ))}
              </ul>
            </div>
            <div style={{ flex: '1 1 260px' }}>
              <div className="kv-label" style={{ marginBottom: 6 }}>
                Test plan
              </div>
              <ul style={{ margin: 0, paddingLeft: 18, color: 'var(--muted)', fontSize: 13 }}>
                {(plan.content.test_plan ?? []).map((c, i) => (
                  <li key={i}>{c}</li>
                ))}
              </ul>
              <div className="kv-label" style={{ marginTop: 12, marginBottom: 6 }}>
                Planned files
              </div>
              <div className="pill-list">
                {(plan.content.planned_files ?? []).length === 0 ? (
                  <span className="faint">none listed</span>
                ) : (
                  plan.content.planned_files.map((f) => (
                    <span className="pill" key={f}>
                      {f}
                    </span>
                  ))
                )}
              </div>
            </div>
          </div>
        </>
      )}
    </div>
  );
}

function DeveloperSection({ results }: { results: { content: DeveloperResultContent; iteration: number }[] }) {
  return (
    <div className="card" data-testid="developer-card">
      <div className="card-head">
        <div>
          <div className="card-title">Developer activity</div>
          <div className="card-sub">What the Developer agent reports changing in the sandbox</div>
        </div>
      </div>
      {results.length === 0 ? (
        <div className="empty">
          <strong>No development output yet</strong>
          File writes happen through the Go tool broker and are recorded as individual tool calls.
        </div>
      ) : (
        results.map((r) => (
          <div className="artifact-section" key={r.iteration}>
            <div className="artifact-title">
              Iteration {r.iteration}
              <Badge tone="info" noDot>
                agent:developer
              </Badge>
            </div>
            <div style={{ fontWeight: 550 }}>{r.content.summary}</div>
            <div className="pill-list" style={{ marginTop: 10 }}>
              {(r.content.files_changed ?? []).map((f) => (
                <span className="pill" key={f}>
                  {f}
                </span>
              ))}
            </div>
            {r.content.notes ? (
              <div className="mono-block" style={{ marginTop: 10 }}>
                {r.content.notes}
              </div>
            ) : null}
          </div>
        ))
      )}
    </div>
  );
}

function QASection({ reports }: { reports: { content: QAReportContent; iteration: number }[] }) {
  return (
    <div className="card" data-testid="qa-card">
      <div className="card-head">
        <div>
          <div className="card-title">QA review</div>
          <div className="card-sub">Independent verification: reads the workspace and runs allowlisted test commands</div>
        </div>
      </div>
      {reports.length === 0 ? (
        <div className="empty">
          <strong>Waiting for QA</strong>
          After the Developer finishes, the QA agent runs tests inside the sandbox and records a verdict.
        </div>
      ) : (
        reports.map((r) => (
          <div className="artifact-section" key={r.iteration}>
            <div className="artifact-title">
              Iteration {r.iteration}
              <Badge tone={r.content.verdict === 'pass' ? 'success' : 'danger'}>{r.content.verdict === 'pass' ? 'PASS' : 'FAIL'}</Badge>
            </div>
            <p>{r.content.summary}</p>
            {(r.content.checks ?? []).length > 0 ? (
              <ul className="check-list" style={{ marginTop: 10 }}>
                {(r.content.checks ?? []).map((c, i) => (
                  <li className="check-item" key={i}>
                    <span className={`check-icon ${c.status}`} aria-hidden="true">
                      {c.status === 'pass' ? '✓' : c.status === 'fail' ? '✕' : '–'}
                    </span>
                    <div>
                      <div className="check-name">{c.name}</div>
                      <div className="check-details">{c.details}</div>
                    </div>
                  </li>
                ))}
              </ul>
            ) : null}
            {(r.content.tests_run ?? []).length > 0 ? (
              <div style={{ marginTop: 12 }}>
                <div className="kv-label" style={{ marginBottom: 6 }}>
                  Commands executed in the sandbox
                </div>
                <div className="table-wrap">
                  <table className="table">
                    <thead>
                      <tr>
                        <th>Command</th>
                        <th className="num">Exit</th>
                        <th>Summary</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(r.content.tests_run ?? []).map((t, i) => (
                        <tr key={i}>
                          <td className="mono">{t.argv.join(' ')}</td>
                          <td className="num">
                            <Badge tone={t.exit_code === 0 ? 'success' : 'danger'} noDot>
                              {t.exit_code}
                            </Badge>
                          </td>
                          <td className="muted">{t.summary}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            ) : null}
            {(r.content.findings ?? []).length > 0 ? (
              <div style={{ marginTop: 12 }}>
                <div className="kv-label" style={{ marginBottom: 6 }}>
                  Findings
                </div>
                <ul style={{ margin: 0, paddingLeft: 18, color: 'var(--rose)', fontSize: 13 }}>
                  {(r.content.findings ?? []).map((f, i) => (
                    <li key={i}>{f}</li>
                  ))}
                </ul>
              </div>
            ) : null}
          </div>
        ))
      )}
    </div>
  );
}

function PolicySection({ policy }: { policy?: { content: PolicyReportContent } }) {
  return (
    <div className="card" data-testid="policy-card">
      <div className="card-head">
        <div>
          <div className="card-title">Automated policy gate</div>
          <div className="card-sub">Deterministic check of the workspace diff against aegisforge.yaml</div>
        </div>
        {policy ? <Badge tone={policy.content.report.passed ? 'success' : 'danger'}>{policy.content.report.passed ? 'PASSED' : 'BLOCKED'}</Badge> : null}
      </div>
      {!policy ? (
        <div className="empty">
          <strong>Gate not reached</strong>
          The policy gate runs after QA approves the workspace diff.
        </div>
      ) : (
        <>
          <div className="kv-list">
            <div>
              <div className="kv-label">Files changed</div>
              <div className="kv-value">{policy.content.report.files_changed}</div>
            </div>
            <div>
              <div className="kv-label">Lines changed</div>
              <div className="kv-value">{policy.content.report.lines_changed}</div>
            </div>
            <div>
              <div className="kv-label">Violations</div>
              <div className="kv-value" style={{ color: policy.content.report.violations.length ? 'var(--rose)' : 'var(--teal)' }}>
                {policy.content.report.violations.length}
              </div>
            </div>
          </div>
          {policy.content.report.violations.length > 0 ? (
            <ul style={{ margin: '12px 0 0', paddingLeft: 18, color: 'var(--rose)', fontSize: 13 }}>
              {policy.content.report.violations.map((v, i) => (
                <li key={i}>{v}</li>
              ))}
            </ul>
          ) : null}
          {(policy.content.changes ?? []).length > 0 ? (
            <div className="table-wrap" style={{ marginTop: 12 }}>
              <table className="table">
                <thead>
                  <tr>
                    <th>File</th>
                    <th>Change</th>
                    <th className="num">+ / −</th>
                    <th className="num">Size</th>
                  </tr>
                </thead>
                <tbody>
                  {(policy.content.changes ?? []).map((c) => (
                    <tr key={c.path}>
                      <td className="mono">{c.path}</td>
                      <td>
                        <Badge tone={c.status === 'deleted' ? 'danger' : c.status === 'added' ? 'success' : 'info'} noDot>
                          {c.status}
                        </Badge>
                      </td>
                      <td className="num">
                        <span style={{ color: 'var(--teal)' }}>+{c.added_lines}</span> / <span style={{ color: 'var(--rose)' }}>−{c.deleted_lines}</span>
                      </td>
                      <td className="num">{c.size} B</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}

function PRSection({ pr, failedReason }: { pr?: { content: PRContent }; failedReason?: string | null }) {
  return (
    <div className="card" data-testid="pr-card">
      <div className="card-head">
        <div>
          <div className="card-title">Pull request</div>
          <div className="card-sub">The only automated output that reaches GitHub — a human reviews and merges</div>
        </div>
        {pr ? <Badge tone="success">opened</Badge> : null}
      </div>
      {pr ? (
        <>
          <div className="kv-list">
            <div>
              <div className="kv-label">Pull request</div>
              <div className="kv-value">#{pr.content.number}</div>
            </div>
            <div>
              <div className="kv-label">Branch</div>
              <div className="kv-value mono">{pr.content.branch}</div>
            </div>
            <div>
              <div className="kv-label">Head commit</div>
              <div className="kv-value mono" title={pr.content.head_sha}>
                {shortSha(pr.content.head_sha)}
              </div>
            </div>
          </div>
          <div style={{ marginTop: 12, display: 'flex', gap: 10, flexWrap: 'wrap', alignItems: 'center' }}>
            <a className="btn btn-primary btn-sm" href={pr.content.url} target="_blank" rel="noreferrer noopener">
              Open PR #{pr.content.number} on GitHub ↗
            </a>
            <span className="badge warn">needs-human-review</span>
            <span className="badge muted">ai-generated</span>
          </div>
          <div className="info-banner" style={{ marginTop: 12 }}>
            AegisForge never merges, approves, auto-merges or deploys. Protected CI must pass on this exact head commit and a
            human must review and merge.
          </div>
        </>
      ) : (
        <div className="empty">
          <strong>No pull request yet</strong>
          {failedReason ? `The run ended without a PR: ${failedReason}` : 'A PR is opened only after QA passes and the policy gate approves.'}
        </div>
      )}
    </div>
  );
}

const ROLE_ORDER = ['architect', 'developer', 'qa'];

/** Detailed view of one run: pipeline diagram, agent activity, artifacts and audit trail. */
export function RunDetailPage() {
  const { id } = useParams<{ id: string }>();
  const runKey = id ?? '';
  const detail = usePolling(() => fetchRun(runKey), 3000, !!runKey, [runKey]);
  const audit = usePolling(() => fetchAudit(runKey), 3000, !!runKey, [runKey]);

  if (!id) return <div className="empty">Missing run id.</div>;
  if (!detail.data) {
    if (detail.error) {
      return (
        <div className="card" role="alert">
          <div className="card-title">Run unavailable</div>
          <div className="form-error">{detail.error}</div>
          <div style={{ marginTop: 12 }}>
            <Link to="/runs" className="btn btn-sm btn-ghost">
              ← Back to runs
            </Link>
          </div>
        </div>
      );
    }
    return <div className="loading">Loading run…</div>;
  }

  const { run, task, artifacts, agent_activity } = detail.data;
  const active = run.status === 'queued' || run.status === 'running';
  const plan = findArtifact<PlanContent>(artifacts, 'plan');
  const devResults = findAllArtifacts<DeveloperResultContent>(artifacts, 'developer_result');
  const qaReports = findAllArtifacts<QAReportContent>(artifacts, 'qa_report');
  const policy = findArtifact<PolicyReportContent>(artifacts, 'policy_report');
  const pr = findArtifact<PRContent>(artifacts, 'pr');

  const activityByRole: Record<string, RoleStats> = {};
  for (const r of agent_activity.model_calls_by_role) activityByRole[r.role] = r;
  for (const role of ROLE_ORDER) {
    if (!activityByRole[role]) {
      activityByRole[role] = {
        role,
        model_calls: 0,
        prompt_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0,
        avg_duration_ms: 0,
        tool_calls: 0,
        tool_denials: 0,
      };
    }
  }
  const roleList = [...ROLE_ORDER.map((r) => activityByRole[r]), ...Object.values(activityByRole).filter((r) => !ROLE_ORDER.includes(r.role))];

  const elapsed = elapsedSeconds(run.started_at ?? run.created_at, run.finished_at);
  const events = audit.data?.events ?? [];

  return (
    <>
      <header className="page-header">
        <div>
          <Link to="/runs" className="small" style={{ color: 'var(--muted)' }}>
            ← Runs
          </Link>
          <h1 className="page-title detail-title" style={{ marginTop: 6 }}>
            <span>
              {task?.repo ?? 'run'} #{task?.issue_number ?? ''} — {task?.issue_title ?? 'Run detail'}
            </span>
            <StatusBadge status={run.status} />
          </h1>
          <div className="detail-meta">
            {task?.issue_url ? (
              <span>
                <a href={task.issue_url} target="_blank" rel="noreferrer noopener">
                  issue ↗
                </a>
              </span>
            ) : null}
            <span>
              Requested by <strong>{task?.requested_by ?? '—'}</strong>
            </span>
            <span>
              Run <strong className="mono">{run.id}</strong>
            </span>
            <span>
              Base <strong className="mono" title={run.base_sha}>{shortSha(run.base_sha)}</strong> on <strong>{task?.base_ref ?? '—'}</strong>
            </span>
            <span>
              Started <strong title={formatDateTime(run.started_at ?? run.created_at)}>{formatTime(run.started_at ?? run.created_at)}</strong>
            </span>
            <span>
              Duration <strong>{formatDuration(elapsed)}</strong>
            </span>
          </div>
        </div>
        <div className="page-actions">
          {active ? <LivePill intervalLabel="3s" /> : null}
          {task?.pr_url ? (
            <a className="btn btn-primary btn-sm" href={task.pr_url} target="_blank" rel="noreferrer noopener">
              PR #{task.pr_number} ↗
            </a>
          ) : null}
        </div>
      </header>

      {detail.error ? (
        <div className="error-banner" role="alert">
          <strong>Refresh failed:</strong> {detail.error}
        </div>
      ) : null}

      {run.error_code ? (
        <div className="error-banner" role="alert" data-testid="run-error">
          <strong>{run.error_code}</strong> — {run.error_message}
        </div>
      ) : null}

      <div className="card" data-testid="pipeline-card">
        <div className="card-head">
          <div>
            <div className="card-title">Agent pipeline</div>
            <div className="card-sub">{describeProgress({ status: run.status, step: run.step, error_code: run.error_code, qa_iterations: run.qa_iterations })}</div>
          </div>
          <Badge tone={run.status === 'failed' ? 'danger' : run.status === 'succeeded' ? 'success' : 'info'} noDot>
            {stepLabel(run.step)}
          </Badge>
        </div>
        <PipelineDiagram run={run} />
      </div>

      <div className="section grid cols-4">
        <StatCard
          label="Spend"
          value={formatUSD(run.spent_usd)}
          sub={`of ${formatUSD(run.budget_usd)} run budget`}
          accent="amber"
        />
        <StatCard
          label="Model calls"
          value={`${run.model_calls}`}
          sub={`of ${run.max_model_calls} max · ${run.attempt} attempt(s)`}
          accent="violet"
        />
        <StatCard
          label="Tokens"
          value={formatTokens(run.prompt_tokens + run.completion_tokens)}
          sub={`${formatTokens(run.prompt_tokens)} prompt · ${formatTokens(run.completion_tokens)} completion`}
          accent="sky"
        />
        <StatCard
          label="QA iterations"
          value={run.qa_iterations}
          sub={`branch ${run.branch_name ?? '—'}`}
          accent="teal"
        />
      </div>

      <div className="section card">
        <div className="card-head">
          <div>
            <div className="card-title">What the agents are doing</div>
            <div className="card-sub">Per-role model usage and sandbox tool calls for this run</div>
          </div>
        </div>
        <div className="grid cols-3" data-testid="role-cards">
          {roleList.map((r) => (
            <div className={`role-card ${r.role}`} key={r.role}>
              <div className="role-name">
                <span>{r.role}</span>
                <Badge tone={r.model_calls > 0 || r.tool_calls > 0 ? 'info' : 'muted'} noDot>
                  {r.model_calls + r.tool_calls > 0 ? 'active' : 'idle'}
                </Badge>
              </div>
              <div className="role-metrics">
                <div>
                  <div className="metric-val">{r.model_calls}</div>
                  <div className="metric-label">model calls</div>
                </div>
                <div>
                  <div className="metric-val">{r.tool_calls}</div>
                  <div className="metric-label">tool calls{r.tool_denials > 0 ? ` · ${r.tool_denials} denied` : ''}</div>
                </div>
                <div>
                  <div className="metric-val">{formatTokens(r.prompt_tokens + r.completion_tokens)}</div>
                  <div className="metric-label">tokens</div>
                </div>
                <div>
                  <div className="metric-val">{formatUSD(r.cost_usd)}</div>
                  <div className="metric-label">cost</div>
                </div>
                <div>
                  <div className="metric-val">{formatDuration(r.avg_duration_ms / 1000)}</div>
                  <div className="metric-label">avg call duration</div>
                </div>
              </div>
            </div>
          ))}
        </div>

        <div style={{ marginTop: 16 }}>
          <div className="kv-label" style={{ marginBottom: 6 }}>
            Recent tool calls through the Go broker
          </div>
          {agent_activity.recent_tools.length === 0 ? (
            <div className="empty">
              <strong>No tool calls yet</strong>
              File reads/writes and test commands appear here as they are brokered.
            </div>
          ) : (
            <div className="table-wrap" data-testid="tools-table">
              <table className="table">
                <thead>
                  <tr>
                    <th>Time</th>
                    <th>Agent</th>
                    <th>Tool</th>
                    <th>Arguments</th>
                    <th>Outcome</th>
                    <th className="num">Duration</th>
                  </tr>
                </thead>
                <tbody>
                  {agent_activity.recent_tools.map((t) => (
                    <tr key={t.id}>
                      <td className="nowrap mono" title={formatDateTime(t.created_at)}>
                        {formatTime(t.created_at)}
                      </td>
                      <td>
                        <Badge tone={roleTone(`agent:${t.role}`)} noDot>
                          {t.role}
                        </Badge>
                      </td>
                      <td className="mono">{t.tool}</td>
                      <td className="args-cell" title={safeStringify(t.arguments, 600)}>
                        {safeStringify(t.arguments, 140) || '—'}
                      </td>
                      <td>
                        {t.ok ? (
                          <Badge tone="success" noDot>
                            ok{t.exit_code != null ? ` · exit ${t.exit_code}` : ''}
                          </Badge>
                        ) : (
                          <Badge tone="danger" noDot>
                            {t.error_code || 'error'}
                          </Badge>
                        )}
                      </td>
                      <td className="num nowrap">{t.duration_ms} ms</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>

      <div className="section grid cols-2">
        <PlanSection plan={plan} />
        <DeveloperSection results={devResults} />
      </div>
      <div className="section grid cols-2">
        <QASection reports={qaReports} />
        <div>
          <PolicySection policy={policy} />
          <PRSection pr={pr} failedReason={run.status === 'failed' ? run.error_message ?? run.error_code ?? null : null} />
        </div>
      </div>

      <div className="section card">
        <div className="card-head">
          <div>
            <div className="card-title">Audit trail</div>
            <div className="card-sub">Append-only record of every decision, agent invocation, policy check and publication</div>
          </div>
          <Badge tone="muted" noDot>
            {events.length} events
          </Badge>
        </div>
        {audit.error && events.length === 0 ? <div className="form-error">Failed to load audit trail: {audit.error}</div> : <AuditTimeline events={events} />}
      </div>
    </>
  );
}
