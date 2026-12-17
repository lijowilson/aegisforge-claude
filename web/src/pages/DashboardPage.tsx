import { Link } from 'react-router-dom';
import { fetchOverview } from '../api';
import { usePolling } from '../hooks';
import type { RunListItem } from '../types';
import {
  elapsedSeconds,
  formatDuration,
  formatPercent,
  formatTokens,
  formatUSD,
  relativeTime,
  shortId,
  stepLabel,
} from '../format';
import { StatCard } from '../components/StatCard';
import { StatusBadge, LivePill } from '../components/StatusBadge';
import { PipelineDiagram } from '../components/PipelineDiagram';
import { DailyTrendChart, RoleActivityChart, TaskStatusChart, ToolUsageChart } from '../components/Charts';
import { RunsTable } from '../components/RunsTable';

function BudgetBar({ used, total }: { used: number; total: number }) {
  const pct = formatPercent(used, total);
  const color = pct >= 90 ? 'var(--rose)' : pct >= 70 ? 'var(--amber)' : 'var(--teal)';
  return (
    <div
      role="progressbar"
      aria-valuenow={Math.round(pct)}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-label="Daily budget used"
      style={{ height: 6, borderRadius: 999, background: 'rgba(147,164,195,0.16)', overflow: 'hidden' }}
    >
      <div style={{ width: `${pct}%`, height: '100%', borderRadius: 999, background: color }} />
    </div>
  );
}

export function ActiveRunCard({ run }: { run: RunListItem }) {
  const elapsed = elapsedSeconds(run.started_at ?? run.created_at, null);
  return (
    <Link
      to={`/runs/${run.id}`}
      className="task-card"
      style={{ display: 'block', color: 'inherit', textDecoration: 'none' }}
      data-testid="active-run-card"
    >
      <div className="task-head">
        <div className="task-title">
          <StatusBadge status={run.status} />
          <span className="task-repo">{run.repo}</span>
          <span className="task-issue">
            #{run.issue_number} — {run.issue_title}
          </span>
        </div>
        <span className="small muted">
          started {relativeTime(run.started_at ?? run.created_at)} · run <span className="mono">{shortId(run.id, 8)}</span>
        </span>
      </div>
      <PipelineDiagram run={run} />
      <div className="task-meta">
        <span>
          Step <strong>{stepLabel(run.step)}</strong>
        </span>
        <span>
          Elapsed <strong>{formatDuration(elapsed)}</strong>
        </span>
        <span>
          Spend <strong>{formatUSD(run.spend_usd)}</strong> / {formatUSD(run.budget_usd)}
        </span>
        <span>
          Model calls <strong>{run.model_calls}</strong> / {run.max_model_calls}
        </span>
        <span>
          QA iterations <strong>{run.qa_iterations}</strong>
        </span>
        <span>
          Requested by <strong>{run.requested_by}</strong>
        </span>
      </div>
    </Link>
  );
}

/** Live operations dashboard: counts, budget, trends, agent activity and active runs. */
export function DashboardPage() {
  const { data, error, loading } = usePolling(() => fetchOverview(), 3000);

  if (!data) {
    if (error) {
      return (
        <div className="card" role="alert">
          <div className="card-title">Dashboard unavailable</div>
          <div className="form-error">{error}</div>
        </div>
      );
    }
    return <div className="loading">{loading ? 'Loading dashboard…' : 'No data.'}</div>;
  }

  const { today } = data;
  const byStatus: Record<string, number> = {};
  for (const s of data.counts.tasks_by_status) byStatus[s.status] = s.count;
  const totalTokens = data.roles.reduce((acc, r) => acc + r.prompt_tokens + r.completion_tokens, 0);

  return (
    <>
      <header className="page-header">
        <div>
          <h1 className="page-title">Dashboard</h1>
          <p className="page-sub">
            Live view of runs, agent activity and spend. GitHub mode: <strong>{data.github_mode}</strong> · model provider:{' '}
            <strong>{data.model_provider}</strong>
          </p>
        </div>
        <div className="page-actions">
          <LivePill intervalLabel="3s" />
        </div>
      </header>

      {error ? (
        <div className="error-banner" role="alert">
          <strong>Refresh failed:</strong> {error} — showing the last successful snapshot.
        </div>
      ) : null}

      <div className="grid cols-6">
        <StatCard
          label="Active runs"
          value={data.active_runs.length}
          sub={`${byStatus.running ?? 0} running · ${byStatus.queued ?? 0} queued`}
          accent="indigo"
        />
        <StatCard label="PRs opened" value={byStatus.pr_opened ?? 0} sub="awaiting human review & merge" accent="teal" />
        <StatCard label="Failed tasks" value={byStatus.failed ?? 0} sub="no pull request opened" accent="rose" />
        <StatCard
          label="Spend today"
          value={formatUSD(today.spend_usd)}
          sub={`of ${formatUSD(today.daily_budget_usd)} daily budget · ${formatUSD(today.budget_remaining_usd)} left`}
          accent="amber"
          spark={<BudgetBar used={today.spend_usd} total={today.daily_budget_usd} />}
        />
        <StatCard
          label="Model calls today"
          value={today.model_calls}
          sub={`${formatTokens(totalTokens)} tokens (14d)`}
          accent="violet"
        />
        <StatCard label="Tool calls today" value={today.tool_calls} sub="broker-validated" accent="sky" />
      </div>

      <div className="section grid cols-2">
        <div className="card">
          <div className="card-head">
            <div>
              <div className="card-title">Runs &amp; spend — last 14 days</div>
              <div className="card-sub">Runs started and failed per day, with model spend on the right axis</div>
            </div>
          </div>
          <DailyTrendChart data={data.daily} />
        </div>
        <div className="card">
          <div className="card-head">
            <div>
              <div className="card-title">Tasks by status</div>
              <div className="card-sub">All-time distribution of accepted tasks</div>
            </div>
          </div>
          <TaskStatusChart statuses={data.counts.tasks_by_status} />
        </div>
      </div>

      <div className="section card">
        <div className="card-head">
          <div>
            <div className="card-title">In progress</div>
            <div className="card-sub">Live pipeline position of every active run</div>
          </div>
          <span className="badge info">{data.active_runs.length} active</span>
        </div>
        {data.active_runs.length === 0 ? (
          <div className="empty">
            <strong>Nothing in progress</strong>
            When an issue triggers a new run it appears here with its current agent step.
          </div>
        ) : (
          data.active_runs.map((run) => <ActiveRunCard key={run.id} run={run} />)
        )}
      </div>

      <div className="section grid cols-2">
        <div className="card">
          <div className="card-head">
            <div>
              <div className="card-title">Agent activity — last 14 days</div>
              <div className="card-sub">Model and tool calls per agent role</div>
            </div>
          </div>
          <RoleActivityChart roles={data.roles} />
          <div className="table-wrap" style={{ marginTop: 12 }}>
            <table className="table" data-testid="role-table">
              <thead>
                <tr>
                  <th>Agent</th>
                  <th className="num">Model calls</th>
                  <th className="num">Tool calls</th>
                  <th className="num">Tokens</th>
                  <th className="num">Cost</th>
                </tr>
              </thead>
              <tbody>
                {data.roles.map((r) => (
                  <tr key={r.role}>
                    <td style={{ textTransform: 'capitalize', fontWeight: 600 }}>{r.role}</td>
                    <td className="num">{r.model_calls}</td>
                    <td className="num">
                      {r.tool_calls}
                      {r.tool_denials > 0 ? <span className="faint"> ({r.tool_denials} denied)</span> : null}
                    </td>
                    <td className="num">{formatTokens(r.prompt_tokens + r.completion_tokens)}</td>
                    <td className="num">{formatUSD(r.cost_usd)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
        <div className="card">
          <div className="card-head">
            <div>
              <div className="card-title">Tools used — last 14 days</div>
              <div className="card-sub">Broker-validated calls; denials highlighted in rose</div>
            </div>
          </div>
          <ToolUsageChart tools={data.tools} />
        </div>
      </div>

      <div className="section card">
        <div className="card-head">
          <div>
            <div className="card-title">Recent runs</div>
            <div className="card-sub">Latest runs across all statuses</div>
          </div>
          <Link to="/runs" className="btn btn-sm btn-ghost">
            View all
          </Link>
        </div>
        <RunsTable runs={data.recent_runs} />
      </div>
    </>
  );
}
