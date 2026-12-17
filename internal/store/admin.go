package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Admin session and repository-management errors.
var (
	ErrRepoExists = errors.New("repository already exists")
	ErrRepoInUse  = errors.New("repository is referenced by existing tasks")
)

// AdminSession is a hashed admin-console login session.
type AdminSession struct {
	TokenHash  string
	Username   string
	CSRFToken  string
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

// CreateAdminSession stores a new session row.
func (s *Store) CreateAdminSession(ctx context.Context, sess AdminSession) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO admin_sessions (token_hash, username, csrf_token, created_at, last_seen_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		sess.TokenHash, sess.Username, sess.CSRFToken, sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt)
	return err
}

// GetAdminSession returns the session for a token hash, or nil when absent.
func (s *Store) GetAdminSession(ctx context.Context, tokenHash string) (*AdminSession, error) {
	var a AdminSession
	err := s.pool.QueryRow(ctx, `
		SELECT token_hash, username, csrf_token, created_at, last_seen_at, expires_at, revoked_at
		FROM admin_sessions WHERE token_hash=$1`, tokenHash).
		Scan(&a.TokenHash, &a.Username, &a.CSRFToken, &a.CreatedAt, &a.LastSeenAt, &a.ExpiresAt, &a.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// TouchAdminSession updates the sliding idle timestamp.
func (s *Store) TouchAdminSession(ctx context.Context, tokenHash string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE admin_sessions SET last_seen_at=$2 WHERE token_hash=$1`, tokenHash, at)
	return err
}

// RevokeAdminSession signs a session out.
func (s *Store) RevokeAdminSession(ctx context.Context, tokenHash string) error {
	_, err := s.pool.Exec(ctx, `UPDATE admin_sessions SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`, tokenHash)
	return err
}

// DeleteExpiredAdminSessions removes sessions that can no longer authenticate.
func (s *Store) DeleteExpiredAdminSessions(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM admin_sessions WHERE expires_at < now() - interval '1 day' OR revoked_at IS NOT NULL`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// SettingRow is one persisted runtime setting.
type SettingRow struct {
	Key       string
	Value     []byte
	UpdatedBy string
	UpdatedAt time.Time
}

// GetSetting returns the setting row or nil when it has never been written.
func (s *Store) GetSetting(ctx context.Context, key string) (*SettingRow, error) {
	var row SettingRow
	err := s.pool.QueryRow(ctx, `SELECT key, value, updated_by, updated_at FROM settings WHERE key=$1`, key).
		Scan(&row.Key, &row.Value, &row.UpdatedBy, &row.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// PutSetting inserts or updates a setting value.
func (s *Store) PutSetting(ctx context.Context, key string, value []byte, updatedBy string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO settings (key, value, updated_by, updated_at) VALUES ($1,$2,$3,now())
		ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_by=EXCLUDED.updated_by, updated_at=now()`,
		key, value, updatedBy)
	return err
}

// ---- Repository management (admin console) --------------------------------

const repoColumns = `id, full_name, enabled, trigger_label, default_branch, COALESCE(manifest, 'null'::jsonb), manifest_sha, created_at, updated_at`

func scanRepo(row pgx.Row) (Repo, error) {
	var r Repo
	err := row.Scan(&r.ID, &r.FullName, &r.Enabled, &r.TriggerLabel, &r.DefaultBranch, &r.Manifest, &r.ManifestSHA, &r.CreatedAt, &r.UpdatedAt)
	if string(r.Manifest) == "null" {
		r.Manifest = nil
	}
	return r, err
}

// ListRepos returns every repository (enabled or not) ordered by name.
func (s *Store) ListRepos(ctx context.Context) ([]Repo, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+repoColumns+` FROM repos ORDER BY full_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Repo{}
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRepoByID returns a repository by primary key, or ErrNotFound.
func (s *Store) GetRepoByID(ctx context.Context, id int64) (*Repo, error) {
	r, err := scanRepo(s.pool.QueryRow(ctx, `SELECT `+repoColumns+` FROM repos WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// CreateRepo adds a repository to the listen allowlist.
func (s *Store) CreateRepo(ctx context.Context, fullName, triggerLabel, defaultBranch string) (Repo, error) {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO repos (full_name, trigger_label, default_branch) VALUES ($1,$2,$3)
		ON CONFLICT (full_name) DO NOTHING`, fullName, triggerLabel, defaultBranch)
	if err != nil {
		return Repo{}, err
	}
	if tag.RowsAffected() == 0 {
		return Repo{}, ErrRepoExists
	}
	r, err := s.GetRepo(ctx, fullName)
	if err != nil {
		return Repo{}, err
	}
	return *r, nil
}

// UpdateRepo updates the mutable repository settings.
func (s *Store) UpdateRepo(ctx context.Context, id int64, enabled bool, triggerLabel, defaultBranch string) (Repo, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE repos SET enabled=$2, trigger_label=$3, default_branch=$4, updated_at=now() WHERE id=$1`,
		id, enabled, triggerLabel, defaultBranch)
	if err != nil {
		return Repo{}, err
	}
	if tag.RowsAffected() == 0 {
		return Repo{}, ErrNotFound
	}
	r, err := s.GetRepoByID(ctx, id)
	if err != nil {
		return Repo{}, err
	}
	return *r, nil
}

// DeleteRepo removes a repository from the allowlist. It refuses when tasks
// still reference the repository (history must be preserved); disable it
// instead.
func (s *Store) DeleteRepo(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM repos WHERE id=$1`, id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return ErrRepoInUse
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
