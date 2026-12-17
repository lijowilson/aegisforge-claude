import { useState } from 'react';
import { fetchRuns } from '../api';
import { usePolling } from '../hooks';
import { LivePill } from '../components/StatusBadge';
import { RunsTable } from '../components/RunsTable';

type Filter = 'active' | 'all';

/** All runs with an Active/All filter; auto-refreshes. */
export function RunsPage() {
  const [filter, setFilter] = useState<Filter>('active');
  const { data, error, loading } = usePolling(
    () => fetchRuns({ active: filter === 'active', limit: 100 }),
    3000,
    true,
    [filter],
  );

  return (
    <>
      <header className="page-header">
        <div>
          <h1 className="page-title">Runs</h1>
          <p className="page-sub">Every task AegisForge has accepted, with live step and outcome.</p>
        </div>
        <div className="page-actions">
          <div className="toolbar" role="tablist" aria-label="Run filter">
            <button
              type="button"
              role="tab"
              aria-selected={filter === 'active'}
              className={`tab${filter === 'active' ? ' active' : ''}`}
              onClick={() => setFilter('active')}
            >
              Active
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={filter === 'all'}
              className={`tab${filter === 'all' ? ' active' : ''}`}
              onClick={() => setFilter('all')}
            >
              All
            </button>
          </div>
          <LivePill intervalLabel="3s" />
        </div>
      </header>

      <div className="card">
        {error ? (
          <div className="error-banner" role="alert" style={{ marginBottom: 12, marginTop: 0 }}>
            <strong>Refresh failed:</strong> {error}
          </div>
        ) : null}
        {!data && loading ? (
          <div className="loading">Loading runs…</div>
        ) : (
          <RunsTable
            runs={data?.runs ?? []}
            emptyTitle={filter === 'active' ? 'No active runs' : 'No runs yet'}
            emptyHint={
              filter === 'active'
                ? 'Runs currently queued or executing appear here.'
                : 'Submit an issue (label it `aegisforge`) to start the first run.'
            }
          />
        )}
      </div>
    </>
  );
}
