// Package audit writes the append-only audit trail. Every payload is passed
// through secret redaction before it is persisted or logged.
package audit

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// MaxPayloadBytes caps stored audit payloads.
const MaxPayloadBytes = 16 * 1024

// Recorder appends audit events.
type Recorder struct {
	store *store.Store
	log   *slog.Logger
}

// New builds a Recorder.
func New(st *store.Store, log *slog.Logger) *Recorder {
	return &Recorder{store: st, log: log}
}

// Record writes an audit event. It never fails the caller: errors are logged
// because an audit write failure must be visible but must not wedge a run.
func (r *Recorder) Record(ctx context.Context, runID, taskID *uuid.UUID, actor, action string, payload map[string]any) {
	if payload == nil {
		payload = map[string]any{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{"error":"payload not serialisable"}`)
	}
	raw = []byte(policy.Truncate(policy.Redact(string(raw)), MaxPayloadBytes))
	// The run's own context may be cancelled when recording a failure; audit
	// writes must still land.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := r.store.AddAudit(wctx, runID, taskID, actor, action, raw); err != nil {
		r.log.Error("audit write failed", "action", action, "error", err)
		return
	}
	r.log.Info("audit", "actor", actor, "action", action, "run_id", runID, "task_id", taskID)
}
