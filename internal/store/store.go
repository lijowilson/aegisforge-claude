package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/lijowilson/aegisforge-claude/migrations"
)

// DBTX is the subset of pgx shared by *pgxpool.Pool and pgx.Tx.
type DBTX interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store wraps the Postgres pool.
type Store struct {
	pool *pgxpool.Pool
}

// New creates a Store over an existing pool.
func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Pool exposes the underlying pool for River.
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Ping verifies database connectivity (used by /readyz).
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// WithTx runs fn inside a transaction, rolling back on error or panic.
func (s *Store) WithTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Migrate applies the embedded SQL migrations and River's own schema.
func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		var exists bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version=$1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		sqlBytes, err := migrations.FS.ReadFile(name)
		if err != nil {
			return err
		}
		if err := s.WithTx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name)
			return err
		}); err != nil {
			return err
		}
	}
	migrator, err := rivermigrate.New(riverpgxv5.New(s.pool), nil)
	if err != nil {
		return fmt.Errorf("river migrator: %w", err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("river migrate: %w", err)
	}
	return nil
}

// ---- Repositories -------------------------------------------------------

// UpsertRepo registers or updates an allowlisted repository.
func (s *Store) UpsertRepo(ctx context.Context, fullName, triggerLabel, defaultBranch string) (Repo, error) {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO repos (full_name, trigger_label, default_branch) VALUES ($1, $2, $3)
		ON CONFLICT (full_name) DO UPDATE SET trigger_label=EXCLUDED.trigger_label,
			default_branch=EXCLUDED.default_branch, enabled=TRUE, updated_at=now()`,
		fullName, triggerLabel, defaultBranch)
	if err != nil {
		return Repo{}, err
	}
	r, err := s.GetRepo(ctx, fullName)
	if err != nil {
		return Repo{}, err
	}
	return *r, nil
}

// GetRepo returns the allowlisted repository or nil when absent.
func (s *Store) GetRepo(ctx context.Context, fullName string) (*Repo, error) {
	var r Repo
	err := s.pool.QueryRow(ctx, `
		SELECT id, full_name, enabled, trigger_label, default_branch, COALESCE(manifest, 'null'::jsonb), manifest_sha, created_at, updated_at
		FROM repos WHERE full_name=$1`, fullName).
		Scan(&r.ID, &r.FullName, &r.Enabled, &r.TriggerLabel, &r.DefaultBranch, &r.Manifest, &r.ManifestSHA, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if string(r.Manifest) == "null" {
		r.Manifest = nil
	}
	return &r, nil
}

// SetRepoManifest caches the pinned manifest observed at ingest.
func (s *Store) SetRepoManifest(ctx context.Context, repoID int64, manifest []byte, sha string) error {
	_, err := s.pool.Exec(ctx, `UPDATE repos SET manifest=$2, manifest_sha=$3, updated_at=now() WHERE id=$1`, repoID, manifest, sha)
	return err
}

// ---- Tasks & runs -------------------------------------------------------

const taskColumns = `id, repo_id, repo_full_name, issue_number, issue_title, issue_body, issue_url,
	requested_by, source, base_ref, base_sha, status, status_reason, pr_number, pr_url, head_sha, created_at, updated_at`

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	err := row.Scan(&t.ID, &t.RepoID, &t.RepoFullName, &t.IssueNumber, &t.IssueTitle, &t.IssueBody,
		&t.IssueURL, &t.RequestedBy, &t.Source, &t.BaseRef, &t.BaseSHA, &t.Status, &t.StatusReason,
		&t.PRNumber, &t.PRURL, &t.HeadSHA, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

// InsertTaskTx inserts a task using the given transaction.
func InsertTaskTx(ctx context.Context, tx pgx.Tx, t Task) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO tasks (id, repo_id, repo_full_name, issue_number, issue_title, issue_body, issue_url,
			requested_by, source, base_ref, base_sha, status, status_reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		t.ID, t.RepoID, t.RepoFullName, t.IssueNumber, t.IssueTitle, t.IssueBody, t.IssueURL,
		t.RequestedBy, t.Source, t.BaseRef, t.BaseSHA, t.Status, t.StatusReason)
	return err
}

// GetTask returns a task by id, or ErrNotFound.
func (s *Store) GetTask(ctx context.Context, id uuid.UUID) (*Task, error) {
	t, err := scanTask(s.pool.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ActiveTaskForIssue returns the active task for (repo, issue), or nil.
func (s *Store) ActiveTaskForIssue(ctx context.Context, db DBTX, repo string, issue int) (*Task, error) {
	t, err := scanTask(db.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks
		WHERE repo_full_name=$1 AND issue_number=$2 AND status IN ('queued','running') LIMIT 1`, repo, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// CountTasksByActorSince counts tasks requested by actor since the given time.
func (s *Store) CountTasksByActorSince(ctx context.Context, db DBTX, actor string, since time.Time) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE requested_by=$1 AND created_at >= $2 AND status <> 'rejected'`, actor, since).Scan(&n)
	return n, err
}

// CountActiveRunsForRepo counts queued or running runs for a repository
// (used by ingest to enforce the per-repo concurrency limit up front).
func (s *Store) CountActiveRunsForRepo(ctx context.Context, db DBTX, repo string, excludeRunID *uuid.UUID) (int, error) {
	var n int
	err := db.QueryRow(ctx, `
		SELECT count(*) FROM runs r JOIN tasks t ON t.id=r.task_id
		WHERE t.repo_full_name=$1 AND r.status IN ('queued','running') AND ($2::uuid IS NULL OR r.id <> $2)`, repo, excludeRunID).Scan(&n)
	return n, err
}

// UpdateTaskStatus sets the task status and reason.
func (s *Store) UpdateTaskStatus(ctx context.Context, db DBTX, id uuid.UUID, status, reason string) error {
	_, err := db.Exec(ctx, `UPDATE tasks SET status=$2, status_reason=$3, updated_at=now() WHERE id=$1`, id, status, reason)
	return err
}

// SetTaskPR records the opened pull request on the task.
func (s *Store) SetTaskPR(ctx context.Context, db DBTX, id uuid.UUID, prNumber int, prURL, headSHA string) error {
	_, err := db.Exec(ctx, `UPDATE tasks SET pr_number=$2, pr_url=$3, head_sha=$4, status='pr_opened', status_reason='', updated_at=now() WHERE id=$1`,
		id, prNumber, prURL, headSHA)
	return err
}

const runColumns = `id, task_id, attempt, status, step, base_sha, manifest, sandbox_id, branch_name,
	budget_usd::float8, spent_usd::float8, max_model_calls, model_calls, prompt_tokens, completion_tokens,
	qa_iterations, error_code, error_message, started_at, finished_at, created_at`

func scanRun(row pgx.Row) (Run, error) {
	var r Run
	err := row.Scan(&r.ID, &r.TaskID, &r.Attempt, &r.Status, &r.Step, &r.BaseSHA, &r.Manifest, &r.SandboxID, &r.BranchName,
		&r.BudgetUSD, &r.SpentUSD, &r.MaxModelCalls, &r.ModelCalls, &r.PromptTokens, &r.CompletionTokens,
		&r.QAIterations, &r.ErrorCode, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt, &r.CreatedAt)
	return r, err
}

// InsertRunTx inserts a queued run in the given transaction.
func InsertRunTx(ctx context.Context, tx pgx.Tx, r Run) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO runs (id, task_id, status, base_sha, manifest, budget_usd, max_model_calls)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		r.ID, r.TaskID, RunQueued, r.BaseSHA, r.Manifest, r.BudgetUSD, r.MaxModelCalls)
	return err
}

// GetRun returns a run by id, or ErrNotFound.
func (s *Store) GetRun(ctx context.Context, id uuid.UUID) (*Run, error) {
	r, err := scanRun(s.pool.QueryRow(ctx, `SELECT `+runColumns+` FROM runs WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// MarkRunStarted moves a queued run into the running state and records the start time.
func (s *Store) MarkRunStarted(ctx context.Context, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET status='running', started_at=COALESCE(started_at, now()), updated_at=now() WHERE id=$1`, id)
	return err
}

// SetRunStep records the checkpoint step name.
func (s *Store) SetRunStep(ctx context.Context, id uuid.UUID, step string) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET step=$2, updated_at=now() WHERE id=$1`, id, step)
	return err
}

// SetRunSandbox records the sandbox container name.
func (s *Store) SetRunSandbox(ctx context.Context, id uuid.UUID, sandboxID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET sandbox_id=$2, updated_at=now() WHERE id=$1`, id, sandboxID)
	return err
}

// SetRunBranch records the branch name chosen for the PR.
func (s *Store) SetRunBranch(ctx context.Context, id uuid.UUID, branch string) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET branch_name=$2, updated_at=now() WHERE id=$1`, id, branch)
	return err
}

// SetRunQAIterations records how many QA iterations have completed.
func (s *Store) SetRunQAIterations(ctx context.Context, id uuid.UUID, n int) error {
	_, err := s.pool.Exec(ctx, `UPDATE runs SET qa_iterations=$2, updated_at=now() WHERE id=$1`, id, n)
	return err
}

// FinishRun sets a terminal run status.
func (s *Store) FinishRun(ctx context.Context, db DBTX, id uuid.UUID, status, code, message string) error {
	var codePtr, msgPtr *string
	if code != "" {
		codePtr = &code
	}
	if message != "" {
		msgPtr = &message
	}
	_, err := db.Exec(ctx, `UPDATE runs SET status=$2, error_code=$3, error_message=$4, finished_at=now(), updated_at=now() WHERE id=$1`,
		id, status, codePtr, msgPtr)
	return err
}

// ---- Budget & accounting ------------------------------------------------

// AuthorizeModelCall reserves one model call against the run and deployment
// budgets. It locks the run row so concurrent calls serialize. Each successful
// authorization increments the run's model_calls counter, even if the
// subsequent provider request fails.
func (s *Store) AuthorizeModelCall(ctx context.Context, runID uuid.UUID, dailyBudgetUSD float64) error {
	return s.WithTx(ctx, func(tx pgx.Tx) error {
		var status string
		var used, maxCalls int
		var spent, budget float64
		err := tx.QueryRow(ctx, `SELECT status, model_calls, max_model_calls, spent_usd::float8, budget_usd::float8
			FROM runs WHERE id=$1 FOR UPDATE`, runID).Scan(&status, &used, &maxCalls, &spent, &budget)
		if err != nil {
			return err
		}
		if status != RunRunning {
			return fmt.Errorf("run is not active (status=%s)", status)
		}
		if used >= maxCalls {
			return fmt.Errorf("model call cap reached (%d/%d): %w", used, maxCalls, ErrBudgetExhausted)
		}
		if spent >= budget {
			return fmt.Errorf("run budget exhausted ($%.4f of $%.2f): %w", spent, budget, ErrBudgetExhausted)
		}
		var today float64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(cost_usd), 0)::float8 FROM model_calls WHERE created_at >= date_trunc('day', now())`).Scan(&today); err != nil {
			return err
		}
		if dailyBudgetUSD > 0 && today >= dailyBudgetUSD {
			return fmt.Errorf("daily model budget exhausted ($%.4f of $%.2f): %w", today, dailyBudgetUSD, ErrBudgetExhausted)
		}
		_, err = tx.Exec(ctx, `UPDATE runs SET model_calls=model_calls+1, updated_at=now() WHERE id=$1`, runID)
		return err
	})
}

// RecordModelCall charges a completed model call to the run and writes the
// accounting row.
func (s *Store) RecordModelCall(ctx context.Context, rec ModelCallRecord) error {
	return s.WithTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO model_calls (run_id, role, provider, model, request_id, prompt_tokens, completion_tokens, cost_usd, duration_ms, finish_reason)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			rec.RunID, rec.Role, rec.Provider, rec.Model, rec.RequestID, rec.PromptTokens, rec.CompletionTokens,
			rec.CostUSD, rec.DurationMS, rec.FinishReason)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runs SET spent_usd=spent_usd+$2, prompt_tokens=prompt_tokens+$3, completion_tokens=completion_tokens+$4, updated_at=now() WHERE id=$1`,
			rec.RunID, rec.CostUSD, rec.PromptTokens, rec.CompletionTokens)
		return err
	})
}

// RecordToolInvocation stores one tool call for audit and replay.
func (s *Store) RecordToolInvocation(ctx context.Context, rec ToolInvocationRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO tool_invocations (run_id, role, tool, arguments, ok, error_code, exit_code, duration_ms, output_bytes)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		rec.RunID, rec.Role, rec.Tool, rec.Arguments, rec.OK, rec.ErrorCode, rec.ExitCode, rec.DurationMS, rec.OutputBytes)
	return err
}

// ReplayableWrite is a persisted successful file mutation used to rebuild a
// sandbox workspace after a crash.
type ReplayableWrite struct {
	Tool      string
	Arguments []byte
}

// ListReplayableWrites returns successful write_file/delete_file invocations
// for a run in chronological order.
func (s *Store) ListReplayableWrites(ctx context.Context, runID uuid.UUID) ([]ReplayableWrite, error) {
	rows, err := s.pool.Query(ctx, `SELECT tool, arguments FROM tool_invocations
		WHERE run_id=$1 AND ok AND tool IN ('write_file','delete_file') ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReplayableWrite
	for rows.Next() {
		var w ReplayableWrite
		if err := rows.Scan(&w.Tool, &w.Arguments); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ---- Artifacts ----------------------------------------------------------

// PutArtifact inserts or replaces (run, kind, iteration) content.
func (s *Store) PutArtifact(ctx context.Context, a Artifact) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO artifacts (run_id, task_id, kind, iteration, content) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (run_id, kind, iteration) DO UPDATE SET content=EXCLUDED.content, created_at=now()`,
		a.RunID, a.TaskID, a.Kind, a.Iteration, a.Content)
	return err
}

// GetArtifact fetches one artifact, returning nil when it does not exist.
func (s *Store) GetArtifact(ctx context.Context, runID uuid.UUID, kind string, iteration int) (*Artifact, error) {
	var a Artifact
	err := s.pool.QueryRow(ctx, `SELECT id, run_id, task_id, kind, iteration, content, created_at
		FROM artifacts WHERE run_id=$1 AND kind=$2 AND iteration=$3`, runID, kind, iteration).
		Scan(&a.ID, &a.RunID, &a.TaskID, &a.Kind, &a.Iteration, &a.Content, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// ListArtifacts returns all artifacts for a run in creation order.
func (s *Store) ListArtifacts(ctx context.Context, runID uuid.UUID) ([]Artifact, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, run_id, task_id, kind, iteration, content, created_at
		FROM artifacts WHERE run_id=$1 ORDER BY id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		var a Artifact
		if err := rows.Scan(&a.ID, &a.RunID, &a.TaskID, &a.Kind, &a.Iteration, &a.Content, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- Audit --------------------------------------------------------------

// AddAudit appends an audit event.
func (s *Store) AddAudit(ctx context.Context, runID, taskID *uuid.UUID, actor, action string, payload []byte) error {
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO audit_events (run_id, task_id, actor, action, payload) VALUES ($1,$2,$3,$4,$5)`,
		runID, taskID, actor, action, payload)
	return err
}

// ListAudit returns audit events for a task or run, in order.
func (s *Store) ListAudit(ctx context.Context, runID, taskID *uuid.UUID, limit int) ([]AuditEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `SELECT id, run_id, task_id, actor, action, payload, created_at FROM audit_events
		WHERE ($1::uuid IS NULL OR run_id=$1) AND ($2::uuid IS NULL OR task_id=$2)
		ORDER BY id LIMIT $3`, runID, taskID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditEvent{}
	for rows.Next() {
		var e AuditEvent
		var rid, tid *uuid.UUID
		if err := rows.Scan(&e.ID, &rid, &tid, &e.Actor, &e.Action, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		if rid != nil {
			str := rid.String()
			e.RunID = &str
		}
		if tid != nil {
			str := tid.String()
			e.TaskID = &str
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- Capability tokens --------------------------------------------------

// CreateRunToken records the nonce of a freshly minted capability token.
func (s *Store) CreateRunToken(ctx context.Context, nonce string, runID uuid.UUID, expiresAt time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO run_tokens (nonce, run_id, expires_at) VALUES ($1,$2,$3)`, nonce, runID, expiresAt)
	return err
}

// CheckRunToken validates that a token nonce is live, unrevoked, unexpired and
// belongs to an active run.
func (s *Store) CheckRunToken(ctx context.Context, nonce string, runID uuid.UUID) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM run_tokens t JOIN runs r ON r.id=t.run_id
			WHERE t.nonce=$1 AND t.run_id=$2 AND t.revoked_at IS NULL AND t.expires_at > now()
			  AND r.status IN ('queued','running')
		)`, nonce, runID).Scan(&ok)
	return ok, err
}

// RevokeRunTokens revokes every capability token issued for a run.
func (s *Store) RevokeRunTokens(ctx context.Context, runID uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `UPDATE run_tokens SET revoked_at=now() WHERE run_id=$1 AND revoked_at IS NULL`, runID)
	return err
}

// ---- Webhook dedupe -----------------------------------------------------

// RecordDelivery stores a webhook delivery id and reports whether it is new.
func (s *Store) RecordDelivery(ctx context.Context, deliveryID, event string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO webhook_deliveries (delivery_id, event) VALUES ($1,$2) ON CONFLICT DO NOTHING`, deliveryID, event)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// TestConcurrent helper assertion that DBTX is satisfied by pool & tx.
var (
	_ DBTX = (*pgxpool.Pool)(nil)
	_ DBTX = (pgx.Tx)(nil)
)
