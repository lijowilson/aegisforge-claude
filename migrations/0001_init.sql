-- AegisForge control-plane schema (migration 0001).
-- This schema deliberately contains no credentials: repositories store only
-- public identifiers, and every privileged action is audited in audit_events.

CREATE TABLE IF NOT EXISTS repos (
    id             BIGSERIAL PRIMARY KEY,
    full_name      TEXT        NOT NULL UNIQUE,
    enabled        BOOLEAN     NOT NULL DEFAULT TRUE,
    trigger_label  TEXT        NOT NULL DEFAULT 'aegisforge',
    default_branch TEXT        NOT NULL DEFAULT 'main',
    manifest       JSONB,
    manifest_sha   TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS tasks (
    id             UUID        PRIMARY KEY,
    repo_id        BIGINT      NOT NULL REFERENCES repos(id),
    repo_full_name TEXT        NOT NULL,
    issue_number   INTEGER     NOT NULL,
    issue_title    TEXT        NOT NULL,
    issue_body     TEXT        NOT NULL DEFAULT '',
    issue_url      TEXT        NOT NULL DEFAULT '',
    requested_by   TEXT        NOT NULL,
    source         TEXT        NOT NULL DEFAULT 'github',
    base_ref       TEXT        NOT NULL DEFAULT 'main',
    base_sha       TEXT        NOT NULL,
    status         TEXT        NOT NULL, -- queued|running|pr_opened|failed|cancelled|rejected
    status_reason  TEXT        NOT NULL DEFAULT '',
    pr_number      INTEGER,
    pr_url         TEXT,
    head_sha       TEXT,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- At most one active task per (repo, issue). Finished tasks stay as history.
CREATE UNIQUE INDEX IF NOT EXISTS tasks_active_issue_idx
    ON tasks (repo_full_name, issue_number)
    WHERE status IN ('queued', 'running');

CREATE INDEX IF NOT EXISTS tasks_actor_idx ON tasks (requested_by, created_at);
CREATE INDEX IF NOT EXISTS tasks_repo_status_idx ON tasks (repo_full_name, status);

CREATE TABLE IF NOT EXISTS runs (
    id                UUID        PRIMARY KEY,
    task_id           UUID        NOT NULL REFERENCES tasks(id),
    attempt           INTEGER     NOT NULL DEFAULT 1,
    status            TEXT        NOT NULL, -- queued|running|succeeded|failed|cancelled
    step              TEXT        NOT NULL DEFAULT '',
    base_sha          TEXT        NOT NULL,
    manifest          JSONB       NOT NULL DEFAULT '{}'::jsonb,
    sandbox_id        TEXT,
    branch_name       TEXT,
    budget_usd        NUMERIC(12,6) NOT NULL,
    spent_usd         NUMERIC(12,6) NOT NULL DEFAULT 0,
    max_model_calls   INTEGER     NOT NULL,
    model_calls       INTEGER     NOT NULL DEFAULT 0,
    prompt_tokens     BIGINT      NOT NULL DEFAULT 0,
    completion_tokens BIGINT      NOT NULL DEFAULT 0,
    qa_iterations     INTEGER     NOT NULL DEFAULT 0,
    error_code        TEXT,
    error_message     TEXT,
    started_at        TIMESTAMPTZ,
    finished_at       TIMESTAMPTZ,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS runs_status_idx ON runs (status);
CREATE INDEX IF NOT EXISTS runs_task_idx ON runs (task_id);

-- Capability tokens issued to the Python agent runtime. The token itself is
-- HMAC-signed and never stored; only its nonce is, so it can be revoked.
CREATE TABLE IF NOT EXISTS run_tokens (
    nonce      TEXT        PRIMARY KEY,
    run_id     UUID        NOT NULL REFERENCES runs(id),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS run_tokens_run_idx ON run_tokens (run_id);

CREATE TABLE IF NOT EXISTS artifacts (
    id         BIGSERIAL   PRIMARY KEY,
    run_id     UUID        NOT NULL REFERENCES runs(id),
    task_id    UUID        NOT NULL REFERENCES tasks(id),
    kind       TEXT        NOT NULL, -- plan|developer_result|qa_report|policy_report|diff|pr
    iteration  INTEGER     NOT NULL DEFAULT 0,
    content    JSONB       NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, kind, iteration)
);

CREATE TABLE IF NOT EXISTS model_calls (
    id                BIGSERIAL     PRIMARY KEY,
    run_id            UUID          NOT NULL REFERENCES runs(id),
    role              TEXT          NOT NULL,
    provider          TEXT          NOT NULL,
    model             TEXT          NOT NULL,
    request_id        TEXT          NOT NULL DEFAULT '',
    prompt_tokens     BIGINT        NOT NULL DEFAULT 0,
    completion_tokens BIGINT        NOT NULL DEFAULT 0,
    cost_usd          NUMERIC(12,6) NOT NULL DEFAULT 0,
    duration_ms       INTEGER       NOT NULL DEFAULT 0,
    finish_reason     TEXT          NOT NULL DEFAULT '',
    created_at        TIMESTAMPTZ   NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS model_calls_run_idx ON model_calls (run_id);
CREATE INDEX IF NOT EXISTS model_calls_created_idx ON model_calls (created_at);

CREATE TABLE IF NOT EXISTS tool_invocations (
    id           BIGSERIAL   PRIMARY KEY,
    run_id       UUID        NOT NULL REFERENCES runs(id),
    role         TEXT        NOT NULL,
    tool         TEXT        NOT NULL,
    arguments    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    ok           BOOLEAN     NOT NULL,
    error_code   TEXT        NOT NULL DEFAULT '',
    exit_code    INTEGER,
    duration_ms  INTEGER     NOT NULL DEFAULT 0,
    output_bytes INTEGER     NOT NULL DEFAULT 0,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS tool_invocations_run_idx ON tool_invocations (run_id, id);

-- Append-only audit trail. Rows are only ever INSERTed.
CREATE TABLE IF NOT EXISTS audit_events (
    id         BIGSERIAL   PRIMARY KEY,
    run_id     UUID,
    task_id    UUID,
    actor      TEXT        NOT NULL,
    action     TEXT        NOT NULL,
    payload    JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS audit_events_run_idx ON audit_events (run_id, id);
CREATE INDEX IF NOT EXISTS audit_events_task_idx ON audit_events (task_id, id);

CREATE TABLE IF NOT EXISTS webhook_deliveries (
    delivery_id TEXT        PRIMARY KEY,
    event       TEXT        NOT NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
