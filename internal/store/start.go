package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TryStartRun atomically checks the per-repository concurrency limit and, if
// there is capacity, moves the run from queued to running. The repository
// advisory lock serialises concurrent workers so two runs of the same repo can
// never both slip past the limit.
func (s *Store) TryStartRun(ctx context.Context, runID uuid.UUID, repoFullName string, limit int) (bool, error) {
	started := false
	err := s.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1))`, "repo-run:"+repoFullName); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM runs WHERE id=$1 FOR UPDATE`, runID).Scan(&status); err != nil {
			return err
		}
		if status != RunQueued {
			// Already running (another worker owns it) or terminal: do not
			// start it a second time.
			started = false
			return nil
		}
		var active int
		if err := tx.QueryRow(ctx, `
			SELECT count(*) FROM runs r JOIN tasks t ON t.id=r.task_id
			WHERE t.repo_full_name=$1 AND r.status='running' AND r.id <> $2`, repoFullName, runID).Scan(&active); err != nil {
			return err
		}
		if limit > 0 && active >= limit {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE runs SET status='running', started_at=COALESCE(started_at, now()), updated_at=now() WHERE id=$1`, runID); err != nil {
			return err
		}
		started = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("try start run: %w", err)
	}
	return started, nil
}

// CountRunningRuns returns the number of running runs across all repos.
func (s *Store) CountRunningRuns(ctx context.Context, db DBTX) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM runs WHERE status='running'`).Scan(&n)
	return n, err
}
