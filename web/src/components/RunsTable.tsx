import type { ReactNode } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import type { RunListItem } from '../types';
import { formatDuration, formatUSD, relativeTime, shortId, stepLabel } from '../format';
import { StatusBadge } from './StatusBadge';

/** Table of runs used on the Dashboard (recent) and Runs page. */
export function RunsTable({ runs, emptyTitle = 'No runs found', emptyHint }: { runs: RunListItem[]; emptyTitle?: string; emptyHint?: string }) {
  const navigate = useNavigate();
  if (runs.length === 0) {
    return (
      <div className="empty">
        <strong>{emptyTitle}</strong>
        {emptyHint ?? 'Runs appear here once an issue is submitted to AegisForge.'}
      </div>
    );
  }
  return (
    <div className="table-wrap">
      <table className="table" data-testid="runs-table">
        <thead>
          <tr>
            <th>Issue</th>
            <th>Status</th>
            <th>Step</th>
            <th className="num">QA iters</th>
            <th className="num">Spend</th>
            <th className="num">Calls</th>
            <th>Started</th>
            <th>Pull request</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((run) => (
            <tr key={run.id} className="clickable" onClick={() => navigate(`/runs/${run.id}`)}>
              <td>
                <div style={{ fontWeight: 600 }}>
                  <span className="mono" style={{ color: 'var(--accent)' }}>
                    {run.repo}
                  </span>{' '}
                  <span className="muted">#{run.issue_number}</span>
                </div>
                <div className="truncate muted" style={{ maxWidth: 340 }}>
                  {run.issue_title}
                </div>
              </td>
              <td>
                <StatusBadge status={run.status} />
              </td>
              <td>
                <span title={run.error_code ?? undefined}>{run.error_code ? <span className="mono" style={{ color: 'var(--rose)' }}>{run.error_code}</span> : stepLabel(run.step)}</span>
                <div className="faint small mono">{shortId(run.id, 8)}</div>
              </td>
              <td className="num">{run.qa_iterations}</td>
              <td className="num">{formatUSD(run.spend_usd)}</td>
              <td className="num">
                {run.model_calls}
                <span className="faint">/{run.max_model_calls}</span>
              </td>
              <td className="nowrap" title={run.started_at ?? run.created_at}>
                {relativeTime(run.started_at ?? run.created_at)}
              </td>
              <td>
                {run.pr_url ? (
                  <a
                    href={run.pr_url}
                    target="_blank"
                    rel="noreferrer noopener"
                    onClick={(e) => e.stopPropagation()}
                    className="nowrap"
                  >
                    #{run.pr_number} ↗
                  </a>
                ) : (
                  <span className="faint">—</span>
                )}
                {run.status === 'running' && (
                  <div className="faint small" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                    <span className="live-dot" aria-hidden="true" />
                    {formatDuration((Date.now() - Date.parse(run.started_at ?? run.created_at)) / 1000)} elapsed
                  </div>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

/** Convenience link to the run detail page (used in tests and cards). */
export function RunLink({ id, children }: { id: string; children: ReactNode }) {
  return <Link to={`/runs/${id}`}>{children}</Link>;
}
