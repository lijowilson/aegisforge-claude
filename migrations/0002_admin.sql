-- Admin console: sessions, runtime settings, repository management.

-- Admin UI sessions. Only the SHA-256 hash of the random session token is
-- stored; a database leak does not yield usable cookies. The CSRF token is
-- bound to the session and required on every state-changing request.
CREATE TABLE IF NOT EXISTS admin_sessions (
    token_hash   TEXT        PRIMARY KEY,
    username     TEXT        NOT NULL,
    csrf_token   TEXT        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ NOT NULL,
    revoked_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS admin_sessions_expires_idx ON admin_sessions (expires_at);

-- Runtime configuration editable from the admin console. Secret values are
-- encrypted with AES-256-GCM by the control plane before they reach this table.
CREATE TABLE IF NOT EXISTS settings (
    key        TEXT        PRIMARY KEY,
    value      JSONB       NOT NULL,
    updated_by TEXT        NOT NULL DEFAULT 'system',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
