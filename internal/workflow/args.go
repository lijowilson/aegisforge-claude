// Package workflow implements AegisForge's durable task workflow on River:
// ingest -> sandbox -> plan -> (develop -> review)* -> policy gate -> PR.
// Every step persists its result as an artifact before moving on, so a
// crashed worker resumes from the last committed checkpoint.
package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// RunArgs is the River job payload for one run workflow.
type RunArgs struct {
	RunID string `json:"run_id"`
}

// Kind implements river.JobArgs.
func (RunArgs) Kind() string { return "run" }

// QueueRuns is the River queue name for workflow jobs.
const QueueRuns = "runs"

// RunError is a workflow error with an explicit retry classification.
// Terminal errors end the run immediately; non-terminal errors are retried by
// River until MaxAttempts.
type RunError struct {
	Terminal bool
	Code     string
	Message  string
	Err      error
}

func (e *RunError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// Unwrap exposes the underlying cause.
func (e *RunError) Unwrap() error { return e.Err }

// SnoozeError asks the worker to reschedule the job without consuming an
// attempt (used when the per-repo concurrency limit is saturated).
type SnoozeError struct{ Duration time.Duration }

func (e *SnoozeError) Error() string {
	return fmt.Sprintf("run deferred for %s (repository concurrency limit)", e.Duration)
}

func transientErr(code, msg string, err error) *RunError {
	return &RunError{Terminal: false, Code: code, Message: msg, Err: err}
}

func terminalErr(code, msg string, err error) *RunError {
	return &RunError{Terminal: true, Code: code, Message: msg, Err: err}
}

// RunWorker is the River worker that drives a run.
type RunWorker struct {
	river.WorkerDefaults[RunArgs]
	Engine *Engine
}

// Work executes (or resumes) a run.
func (w *RunWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	runID, err := uuid.Parse(job.Args.RunID)
	if err != nil {
		return river.JobCancel(fmt.Errorf("invalid run id in job args: %w", err))
	}
	err = w.Engine.ExecuteRun(ctx, runID, job.Attempt, job.MaxAttempts)
	if err == nil {
		return nil
	}
	var snooze *SnoozeError
	if errors.As(err, &snooze) {
		return river.JobSnooze(snooze.Duration)
	}
	var re *RunError
	if errors.As(err, &re) && re.Terminal {
		return river.JobCancel(err)
	}
	return err
}

// Timeout bounds a single job execution.
func (w *RunWorker) Timeout(*river.Job[RunArgs]) time.Duration {
	return w.Engine.cfg.RunTimeout + 20*time.Minute
}

// compile-time interface check
var _ river.Worker[RunArgs] = (*RunWorker)(nil)

// run status helper used in tests
func runIsTerminal(status string) bool {
	return status == store.RunSucceeded || status == store.RunFailed || status == store.RunCancelled
}
