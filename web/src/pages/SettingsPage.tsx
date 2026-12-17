import { useCallback, useEffect, useState, type FormEvent } from 'react';
import {
  createRepo,
  deleteRepo,
  fetchModelSettings,
  fetchRepos,
  updateModelSettings,
  updateRepo,
} from '../api';
import type { ModelSettingsView, Repo, ReposResponse } from '../types';
import { formatDateTime } from '../format';
import { Badge } from '../components/StatusBadge';

const PROVIDER_LABELS: Record<string, string> = {
  openrouter: 'OpenRouter (OpenAI-compatible)',
  openai: 'OpenAI-compatible endpoint',
  fake: 'Fake (deterministic demo provider, dev only)',
};

const ROLES: { key: string; label: string; hint: string }[] = [
  { key: 'architect', label: 'Architect model', hint: 'Explores the repo and writes the plan' },
  { key: 'developer', label: 'Developer model', hint: 'Writes code and tests' },
  { key: 'qa', label: 'QA model', hint: 'Runs tests and issues a pass/fail verdict' },
];

/** Repositories allowlist management card. */
function RepositoriesCard() {
  const [data, setData] = useState<ReposResponse | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [fullName, setFullName] = useState('');
  const [triggerLabel, setTriggerLabel] = useState('');
  const [defaultBranch, setDefaultBranch] = useState('');
  const [formError, setFormError] = useState<string | null>(null);
  const [formSuccess, setFormSuccess] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const reload = useCallback(async () => {
    try {
      setData(await fetchRepos());
      setLoadError(null);
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err));
    }
  }, []);

  useEffect(() => {
    void reload();
  }, [reload]);

  async function handleAdd(e: FormEvent) {
    e.preventDefault();
    setFormError(null);
    setFormSuccess(null);
    const name = fullName.trim();
    if (!name || !name.includes('/')) {
      setFormError('Enter a repository in owner/name form (for example acme/service-a).');
      return;
    }
    setBusy(true);
    try {
      const payload: { full_name: string; trigger_label?: string; default_branch?: string } = { full_name: name };
      if (triggerLabel.trim()) payload.trigger_label = triggerLabel.trim();
      if (defaultBranch.trim()) payload.default_branch = defaultBranch.trim();
      const res = await createRepo(payload);
      setFormSuccess(`Added ${res.repo.full_name}. AegisForge will now listen for \`${res.repo.trigger_label}\` on ${res.repo.default_branch}.`);
      setFullName('');
      setTriggerLabel('');
      setDefaultBranch('');
      await reload();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  async function handleToggle(repo: Repo) {
    setFormError(null);
    setFormSuccess(null);
    try {
      const res = await updateRepo(repo.id, { enabled: !repo.enabled });
      setFormSuccess(`${res.repo.full_name} is now ${res.repo.enabled ? 'enabled' : 'disabled'}.`);
      await reload();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    }
  }

  async function handleDelete(repo: Repo) {
    if (!window.confirm(`Remove ${repo.full_name} from the allowlist? Existing task history is kept.`)) return;
    setFormError(null);
    setFormSuccess(null);
    try {
      await deleteRepo(repo.id);
      setFormSuccess(`Removed ${repo.full_name}.`);
      await reload();
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    }
  }

  const defaultLabel = data?.default_trigger_label ?? 'aegisforge';

  return (
    <div className="card" data-testid="repositories-card">
      <div className="card-head">
        <div>
          <div className="card-title">Repositories AegisForge listens to</div>
          <div className="card-sub">
            Only issues in these repositories, opened or labelled by a human with write access, can start a run.
          </div>
        </div>
        <Badge tone="muted" noDot>
          {data ? `${data.repos.length} configured` : '…'}
        </Badge>
      </div>

      {data?.github_mode === 'fake' ? (
        <div className="info-banner" style={{ marginBottom: 14 }}>
          GitHub is running in <strong>fake mode</strong>. Repositories listed here are recorded, but the in-process fake
          GitHub only serves fixtures configured via <span className="mono">AEGIS_FAKE_REPOS</span>.
        </div>
      ) : null}

      {loadError ? (
        <div className="form-error" role="alert">
          Failed to load repositories: {loadError}
        </div>
      ) : null}

      <form onSubmit={handleAdd} className="form-row" aria-label="Add repository" noValidate>
        <div className="field" style={{ flex: '2 1 220px' }}>
          <label htmlFor="repo-full-name">Repository</label>
          <input
            id="repo-full-name"
            className="input mono"
            placeholder="owner/name"
            value={fullName}
            onChange={(e) => setFullName(e.target.value)}
            disabled={busy}
            autoComplete="off"
          />
        </div>
        <div className="field">
          <label htmlFor="repo-trigger-label">Trigger label</label>
          <input
            id="repo-trigger-label"
            className="input"
            placeholder={defaultLabel}
            value={triggerLabel}
            onChange={(e) => setTriggerLabel(e.target.value)}
            disabled={busy}
            autoComplete="off"
          />
        </div>
        <div className="field">
          <label htmlFor="repo-default-branch">Default branch</label>
          <input
            id="repo-default-branch"
            className="input mono"
            placeholder="main"
            value={defaultBranch}
            onChange={(e) => setDefaultBranch(e.target.value)}
            disabled={busy}
            autoComplete="off"
          />
        </div>
        <button type="submit" className="btn btn-primary" disabled={busy}>
          {busy ? 'Adding…' : 'Add repository'}
        </button>
      </form>
      {formError ? (
        <div className="form-error" role="alert">
          {formError}
        </div>
      ) : null}
      {formSuccess ? (
        <div className="form-success" role="status">
          {formSuccess}
        </div>
      ) : null}

      <div className="table-wrap" style={{ marginTop: 16 }}>
        {!data ? (
          <div className="loading">Loading repositories…</div>
        ) : data.repos.length === 0 ? (
          <div className="empty">
            <strong>No repositories configured</strong>
            Add the first repository above, or set <span className="mono">AEGIS_ALLOWED_REPOS</span>.
          </div>
        ) : (
          <table className="table" data-testid="repos-table">
            <thead>
              <tr>
                <th>Repository</th>
                <th>Trigger label</th>
                <th>Default branch</th>
                <th>Status</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {data.repos.map((repo) => (
                <tr key={repo.id}>
                  <td className="mono" style={{ fontWeight: 600 }}>
                    {repo.full_name}
                  </td>
                  <td>
                    <span className="pill">{repo.trigger_label}</span>
                  </td>
                  <td className="mono muted">{repo.default_branch}</td>
                  <td>
                    <Badge tone={repo.enabled ? 'success' : 'muted'}>{repo.enabled ? 'Enabled' : 'Disabled'}</Badge>
                  </td>
                  <td>
                    <div className="toolbar">
                      <button type="button" className="btn btn-sm" onClick={() => void handleToggle(repo)}>
                        {repo.enabled ? 'Disable' : 'Enable'}
                      </button>
                      <button type="button" className="btn btn-sm btn-danger" onClick={() => void handleDelete(repo)}>
                        Delete
                      </button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </div>
  );
}

/** Model provider, per-role model ids and the write-only LLM API key. */
function ModelSettingsCard() {
  const [view, setView] = useState<ModelSettingsView | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [provider, setProvider] = useState('');
  const [baseUrl, setBaseUrl] = useState('');
  const [models, setModels] = useState<Record<string, string>>({});
  const [apiKey, setApiKey] = useState('');
  const [formError, setFormError] = useState<string | null>(null);
  const [formSuccess, setFormSuccess] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const applyView = useCallback((v: ModelSettingsView) => {
    setView(v);
    setProvider(v.provider);
    setBaseUrl(v.base_url ?? '');
    setModels({
      architect: v.models?.architect ?? '',
      developer: v.models?.developer ?? '',
      qa: v.models?.qa ?? '',
    });
  }, []);

  useEffect(() => {
    let cancelled = false;
    fetchModelSettings()
      .then((v) => {
        if (!cancelled) applyView(v);
      })
      .catch((err) => {
        if (!cancelled) setLoadError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [applyView]);

  async function handleSave(e: FormEvent) {
    e.preventDefault();
    setFormError(null);
    setFormSuccess(null);
    setBusy(true);
    try {
      const payload: { provider: string; base_url: string; models: Record<string, string>; api_key?: string } = {
        provider,
        base_url: provider === 'fake' ? '' : baseUrl.trim(),
        models: { architect: models.architect.trim(), developer: models.developer.trim(), qa: models.qa.trim() },
      };
      if (apiKey.trim()) payload.api_key = apiKey.trim();
      const updated = await updateModelSettings(payload);
      applyView(updated);
      setApiKey('');
      setFormSuccess('Model settings saved. New model calls use this configuration immediately — no restart needed.');
    } catch (err) {
      setFormError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  const providers = view?.available_providers ?? ['openrouter', 'openai'];
  const isFake = provider === 'fake';

  return (
    <div className="card" data-testid="model-settings-card">
      <div className="card-head">
        <div>
          <div className="card-title">Model provider &amp; API token</div>
          <div className="card-sub">
            The token is stored encrypted (AES-256-GCM) in the control plane and is never returned by the API.
          </div>
        </div>
        {view ? (
          <Badge tone={view.source === 'database' ? 'success' : 'muted'} noDot>
            {view.source === 'database' ? 'saved in database' : 'from environment'}
          </Badge>
        ) : null}
      </div>

      {loadError ? (
        <div className="form-error" role="alert">
          Failed to load model settings: {loadError}
        </div>
      ) : null}

      {!view ? (
        <div className="loading">Loading model settings…</div>
      ) : (
        <form onSubmit={handleSave} aria-label="Model settings" noValidate>
          <div className="form-row">
            <div className="field" style={{ flex: '1 1 200px' }}>
              <label htmlFor="model-provider">Provider</label>
              <select id="model-provider" className="select" value={provider} onChange={(e) => setProvider(e.target.value)} disabled={busy}>
                {providers.map((p) => (
                  <option key={p} value={p}>
                    {PROVIDER_LABELS[p] ?? p}
                  </option>
                ))}
              </select>
            </div>
            <div className="field" style={{ flex: '2 1 240px' }}>
              <label htmlFor="model-base-url">Base URL</label>
              <input
                id="model-base-url"
                className="input mono"
                placeholder={isFake ? 'not used by the fake provider' : 'https://openrouter.ai/api/v1'}
                value={isFake ? '' : baseUrl}
                onChange={(e) => setBaseUrl(e.target.value)}
                disabled={busy || isFake}
                autoComplete="off"
              />
            </div>
          </div>

          <div className="field" style={{ marginTop: 12 }}>
            <label htmlFor="model-api-key">API token</label>
            <input
              id="model-api-key"
              type="password"
              className="input mono"
              autoComplete="new-password"
              placeholder={
                view.api_key_configured
                  ? `Configured${view.api_key_last4 ? ` (ends …${view.api_key_last4})` : ''} — leave blank to keep`
                  : 'Enter the model provider API key'
              }
              value={apiKey}
              onChange={(e) => setApiKey(e.target.value)}
              disabled={busy}
            />
            <div className="form-hint">
              Write-only: the current token is never shown. {view.api_key_configured ? 'Fill this only to rotate the token.' : 'Required for OpenRouter / OpenAI-compatible providers.'}
            </div>
          </div>

          <div className="divider" />

          <div className="grid cols-3" style={{ gap: 12 }}>
            {ROLES.map((r) => (
              <div className="field" key={r.key}>
                <label htmlFor={`model-${r.key}`}>{r.label}</label>
                <input
                  id={`model-${r.key}`}
                  className="input mono"
                  placeholder="anthropic/claude-opus-5-5"
                  value={models[r.key] ?? ''}
                  onChange={(e) => setModels((m) => ({ ...m, [r.key]: e.target.value }))}
                  disabled={busy}
                  autoComplete="off"
                />
                <div className="form-hint">{r.hint}</div>
              </div>
            ))}
          </div>

          {formError ? (
            <div className="form-error" role="alert">
              {formError}
            </div>
          ) : null}
          {formSuccess ? (
            <div className="form-success" role="status">
              {formSuccess}
            </div>
          ) : null}

          <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginTop: 16, flexWrap: 'wrap' }}>
            <button type="submit" className="btn btn-primary" disabled={busy}>
              {busy ? 'Saving…' : 'Save model settings'}
            </button>
            {view.updated_at ? (
              <span className="small faint">
                Last saved {formatDateTime(view.updated_at)}
                {view.updated_by ? ` by ${view.updated_by}` : ''}
              </span>
            ) : (
              <span className="small faint">Currently using environment defaults (AEGIS_MODEL_*).</span>
            )}
          </div>
        </form>
      )}
    </div>
  );
}

/** Settings page: repositories to listen to, model provider / token, runtime behavior. */
export function SettingsPage() {
  return (
    <>
      <header className="page-header">
        <div>
          <h1 className="page-title">Settings</h1>
          <p className="page-sub">Runtime configuration — changes apply immediately, without restarting the control plane.</p>
        </div>
      </header>
      <div className="settings-grid">
        <RepositoriesCard />
        <ModelSettingsCard />
      </div>
    </>
  );
}
