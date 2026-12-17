package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/lijowilson/aegisforge-claude/internal/agentclient"
	"github.com/lijowilson/aegisforge-claude/internal/audit"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// Ingest sentinel errors.
var (
	ErrActiveTaskExists = errors.New("an active task already exists for this issue")
	ErrActorRateLimited = errors.New("requester has exceeded the hourly task rate limit")
	ErrRepoBusy         = errors.New("repository already has the maximum number of concurrent runs")
	ErrRepoNotAllowed   = errors.New("repository is not allowlisted or is disabled")
	ErrManifestInvalid  = errors.New("repository aegisforge.yaml is invalid")
	ErrInvalidRepoName  = errors.New("repository name must be owner/name")
)

// SubmitIssueInput is a request to start work on a GitHub issue.
type SubmitIssueInput struct {
	RepoFullName string
	IssueNumber  int
	IssueTitle   string
	IssueBody    string
	IssueURL     string
	Labels       []string
	RequestedBy  string
	Source       string // github | manual | fake
	BaseRef      string // optional override of the repository default branch
}

// Engine owns the durable workflow logic.
type Engine struct {
	cfg     config.Config
	store   *store.Store
	river   *river.Client[pgx.Tx]
	gh      github.Client
	invoker agentclient.Invoker
	sbx     sandbox.Sandbox
	tokens  *policy.TokenManager
	audit   *audit.Recorder
	metrics *metrics.Metrics
	log     *slog.Logger
	now     func() time.Time
}

// NewEngine constructs an Engine. Call SetRiver before ingesting tasks.
func NewEngine(
	cfg config.Config,
	st *store.Store,
	gh github.Client,
	invoker agentclient.Invoker,
	sbx sandbox.Sandbox,
	tokens *policy.TokenManager,
	rec *audit.Recorder,
	m *metrics.Metrics,
	log *slog.Logger,
) *Engine {
	return &Engine{
		cfg: cfg, store: st, gh: gh, invoker: invoker, sbx: sbx, tokens: tokens,
		audit: rec, metrics: m, log: log, now: time.Now,
	}
}

// SetRiver attaches the River client used for transactional job insertion.
func (e *Engine) SetRiver(c *river.Client[pgx.Tx]) { e.river = c }

// Audit exposes the audit recorder to the API layer.
func (e *Engine) Audit() *audit.Recorder { return e.audit }

// CommentOnIssue posts a best-effort comment to the task's issue.
func (e *Engine) CommentOnIssue(ctx context.Context, task *store.Task, body string) {
	e.commentOnIssue(ctx, task, body)
}

func (e *Engine) setStep(ctx context.Context, runID uuid.UUID, step string) {
	if err := e.store.SetRunStep(ctx, runID, step); err != nil {
		e.log.Warn("failed to persist run step", "run_id", runID, "step", step, "error", err)
	}
}

func splitRepo(full string) (owner, name string, err error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", ErrInvalidRepoName
	}
	return owner, name, nil
}

func manifestFromRun(raw []byte) (policy.Manifest, error) {
	if len(raw) == 0 {
		return policy.DefaultManifest(), nil
	}
	var m policy.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return policy.Manifest{}, fmt.Errorf("decode run manifest: %w", err)
	}
	if m.Version == 0 {
		return policy.DefaultManifest(), nil
	}
	return m.Normalize(), nil
}

// SubmitIssue validates an issue trigger, pins the manifest and base commit,
// creates a task + run, and enqueues the River job atomically.
func (e *Engine) SubmitIssue(ctx context.Context, in SubmitIssueInput) (*store.Task, *store.Run, error) {
	owner, name, err := splitRepo(in.RepoFullName)
	if err != nil {
		return nil, nil, err
	}
	repo, err := e.store.GetRepo(ctx, in.RepoFullName)
	if err != nil {
		return nil, nil, err
	}
	if repo == nil || !repo.Enabled {
		return nil, nil, ErrRepoNotAllowed
	}
	baseRef := in.BaseRef
	if baseRef == "" {
		baseRef = repo.DefaultBranch
	}
	baseSHA, err := e.gh.GetRef(ctx, owner, name, baseRef)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve base ref %s: %w", baseRef, err)
	}

	manifest := policy.DefaultManifest()
	if content, found, err := e.gh.GetRepoContent(ctx, owner, name, policy.ManifestFileName, baseSHA); err != nil {
		return nil, nil, fmt.Errorf("load %s: %w", policy.ManifestFileName, err)
	} else if found {
		parsed, perr := policy.ParseManifest(content)
		if perr != nil {
			e.audit.Record(ctx, nil, nil, "system", "task.rejected", map[string]any{
				"repo": in.RepoFullName, "issue": in.IssueNumber, "reason": perr.Error(),
			})
			return nil, nil, fmt.Errorf("%w: %v", ErrManifestInvalid, perr)
		}
		manifest = parsed
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, nil, err
	}
	_ = e.store.SetRepoManifest(ctx, repo.ID, manifestJSON, baseSHA)

	taskID, runID := uuid.New(), uuid.New()
	now := e.now()
	task := store.Task{
		ID: taskID, RepoID: repo.ID, RepoFullName: in.RepoFullName, IssueNumber: in.IssueNumber,
		IssueTitle: in.IssueTitle, IssueBody: in.IssueBody, IssueURL: in.IssueURL,
		RequestedBy: in.RequestedBy, Source: in.Source, BaseRef: baseRef, BaseSHA: baseSHA,
		Status: store.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}
	run := store.Run{
		ID: runID, TaskID: taskID, Status: store.RunQueued, BaseSHA: baseSHA, Manifest: manifestJSON,
		BudgetUSD: e.cfg.RunBudgetUSD, MaxModelCalls: e.cfg.MaxModelCallsPerRun, CreatedAt: now,
	}
	err = e.store.WithTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 1))`, "repo-run:"+in.RepoFullName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 2))`, fmt.Sprintf("issue:%s#%d", in.RepoFullName, in.IssueNumber)); err != nil {
			return err
		}
		active, err := e.store.ActiveTaskForIssue(ctx, tx, in.RepoFullName, in.IssueNumber)
		if err != nil {
			return err
		}
		if active != nil {
			return ErrActiveTaskExists
		}
		n, err := e.store.CountTasksByActorSince(ctx, tx, in.RequestedBy, now.Add(-time.Hour))
		if err != nil {
			return err
		}
		if e.cfg.MaxTasksPerActorPerHour > 0 && n >= e.cfg.MaxTasksPerActorPerHour {
			return ErrActorRateLimited
		}
		busy, err := e.store.CountActiveRunsForRepo(ctx, tx, in.RepoFullName, nil)
		if err != nil {
			return err
		}
		if e.cfg.MaxConcurrentRunsPerRepo > 0 && busy >= e.cfg.MaxConcurrentRunsPerRepo {
			return ErrRepoBusy
		}
		running, err := e.store.CountRunningRuns(ctx, tx)
		if err != nil {
			return err
		}
		if e.cfg.MaxConcurrentRuns > 0 && running >= e.cfg.MaxConcurrentRuns {
			return ErrRepoBusy
		}
		if err := store.InsertTaskTx(ctx, tx, task); err != nil {
			return err
		}
		if err := store.InsertRunTx(ctx, tx, run); err != nil {
			return err
		}
		if e.river == nil {
			return errors.New("river client is not attached")
		}
		_, err = e.river.InsertTx(ctx, tx, RunArgs{RunID: runID.String()}, &river.InsertOpts{
			Queue: QueueRuns, MaxAttempts: 3, Tags: []string{"run"},
		})
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	e.audit.Record(ctx, &runID, &taskID, "human:"+in.RequestedBy, "task.created", map[string]any{
		"repo": in.RepoFullName, "issue": in.IssueNumber, "base_sha": baseSHA, "source": in.Source, "run_id": runID.String(),
	})
	e.audit.Record(ctx, &runID, &taskID, "system", "run.queued", map[string]any{
		"budget_usd": run.BudgetUSD, "max_model_calls": run.MaxModelCalls,
	})
	return &task, &run, nil
}

// ExecuteRun drives one River attempt of a run. See package docs.
func (e *Engine) ExecuteRun(ctx context.Context, runID uuid.UUID, attempt, maxAttempts int) error {
	run, err := e.store.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return terminalErr("not_found", "run not found", err)
		}
		return transientErr("internal", "load run", err)
	}
	if runIsTerminal(run.Status) {
		return nil
	}
	task, err := e.store.GetTask(ctx, run.TaskID)
	if err != nil {
		return transientErr("internal", "load task", err)
	}
	repoFull := task.RepoFullName

	if run.Status == store.RunQueued {
		started, err := e.store.TryStartRun(ctx, runID, repoFull, e.cfg.MaxConcurrentRunsPerRepo)
		if err != nil {
			return transientErr("internal", "start run", err)
		}
		if !started {
			fresh, ferr := e.store.GetRun(ctx, runID)
			if ferr == nil && runIsTerminal(fresh.Status) {
				return nil
			}
			return &SnoozeError{Duration: 10 * time.Second}
		}
		run.Status = store.RunRunning
		_ = e.store.UpdateTaskStatus(ctx, e.store.Pool(), task.ID, store.TaskRunning, "")
		if e.metrics != nil {
			e.metrics.RunsStarted.Add(1)
		}
		e.audit.Record(ctx, &run.ID, &task.ID, "system", "run.started", map[string]any{"attempt": attempt})
	}

	runCtx, cancel := context.WithTimeout(ctx, e.cfg.RunTimeout)
	defer cancel()
	err = e.execute(runCtx, run, task)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		// Job cancelled (shutdown) or River timeout: leave the run resumable.
		return ctx.Err()
	}
	var re *RunError
	if !errors.As(err, &re) {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			re = terminalErr("run_timeout", "run exceeded its time budget", err)
		} else {
			re = transientErr("internal", "unexpected workflow error", err)
		}
	}
	deadlineHit := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	isLast := re.Terminal || attempt >= maxAttempts || deadlineHit
	if !isLast {
		e.log.Warn("run attempt failed; River will retry",
			"run_id", runID, "attempt", attempt, "max_attempts", maxAttempts, "code", re.Code, "error", re.Err)
		e.audit.Record(ctx, &run.ID, &task.ID, "system", "run.attempt_failed", map[string]any{
			"attempt": attempt, "code": re.Code, "message": policy.Truncate(re.Message, 500),
		})
		return re
	}
	code, msg := re.Code, re.Message
	if !re.Terminal {
		if deadlineHit {
			code = "run_timeout"
		}
		msg = fmt.Sprintf("gave up after %d attempt(s): %s", attempt, msg)
	}
	e.finalizeFailure(run, task, code, msg)
	return &RunError{Terminal: true, Code: code, Message: msg, Err: re.Err}
}

// runState is the in-memory context carried across workflow steps.
type runState struct {
	run       *store.Run
	task      *store.Task
	owner     string
	name      string
	manifest  policy.Manifest
	sandboxID string
	baseFiles map[string][]byte
}

func (e *Engine) execute(ctx context.Context, run *store.Run, task *store.Task) error {
	owner, name, err := splitRepo(task.RepoFullName)
	if err != nil {
		return terminalErr("invalid_repo", err.Error(), err)
	}
	manifest, err := manifestFromRun(run.Manifest)
	if err != nil {
		return terminalErr("invalid_manifest", err.Error(), err)
	}

	e.setStep(ctx, run.ID, "sandbox")
	baseFiles, sandboxID, err := e.ensureSandbox(ctx, run, task, owner, name)
	if err != nil {
		return err
	}
	rs := &runState{run: run, task: task, owner: owner, name: name, manifest: manifest, sandboxID: sandboxID, baseFiles: baseFiles}

	plan, err := e.ensurePlan(ctx, rs)
	if err != nil {
		return err
	}

	passed, lastQA, err := e.runBuildLoop(ctx, rs, plan)
	if err != nil {
		return err
	}
	if !passed {
		reason := "QA did not approve the change after the configured number of iterations"
		if len(lastQA) > 0 {
			if summary := extractString(lastQA, "summary"); summary != "" {
				reason = "QA rejected the change: " + summary
			}
		}
		return terminalErr("qa_failed", reason, nil)
	}

	e.setStep(ctx, run.ID, "evaluating")
	changes, report, err := e.evaluate(ctx, rs)
	if err != nil {
		return err
	}
	if !report.Passed {
		return terminalErr("policy_violation", strings.Join(report.Violations, "; "), nil)
	}

	pr, err := e.publish(ctx, rs, plan, lastQA, report, changes)
	if err != nil {
		return err
	}
	e.finalizeSuccess(run, task, pr)
	return nil
}

// ensureSandbox returns the base snapshot and a live sandbox holding the base
// commit plus any previously recorded agent writes (replayed after a crash).
func (e *Engine) ensureSandbox(ctx context.Context, run *store.Run, task *store.Task, owner, name string) (map[string][]byte, string, error) {
	tarball, err := e.gh.DownloadTarball(ctx, owner, name, run.BaseSHA)
	if err != nil {
		return nil, "", transientErr("sandbox_setup", "download repository tarball", err)
	}
	baseFiles, err := extractTarball(tarball)
	if err != nil {
		return nil, "", terminalErr("sandbox_setup", err.Error(), err)
	}

	if run.SandboxID != nil && *run.SandboxID != "" {
		alive, aerr := e.sbx.Alive(ctx, *run.SandboxID)
		if aerr == nil && alive {
			return baseFiles, *run.SandboxID, nil
		}
	}

	spec := sandbox.Spec{
		ID: run.ID.String(), Image: e.cfg.SandboxImage, Runtime: e.cfg.SandboxRuntime,
		MemoryMB: e.cfg.SandboxMemoryMB, CPUs: e.cfg.SandboxCPUs, PidsLimit: e.cfg.SandboxPidsLimit,
		WorkspaceMB: e.cfg.SandboxWorkspaceMB, TempMB: e.cfg.SandboxTempMB,
		CommandTimeout: e.cfg.SandboxCommandTimeout,
	}
	id, err := e.sbx.Create(ctx, spec)
	if err != nil {
		return nil, "", transientErr("sandbox_unavailable", "create sandbox", err)
	}
	if err := e.sbx.Seed(ctx, id, baseFiles); err != nil {
		_ = e.sbx.Destroy(context.Background(), id)
		return nil, "", transientErr("sandbox_unavailable", "seed sandbox", err)
	}

	// Replay successful writes from earlier attempts so a recreated sandbox
	// converges on the workspace the crashed attempt left behind.
	writes, err := e.store.ListReplayableWrites(ctx, run.ID)
	if err != nil {
		_ = e.sbx.Destroy(context.Background(), id)
		return nil, "", transientErr("internal", "load replayable writes", err)
	}
	replayed := 0
	for _, w := range writes {
		var args struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(w.Arguments, &args); err != nil || args.Path == "" {
			continue
		}
		clean, cerr := policy.CleanRelPath(args.Path)
		if cerr != nil {
			continue
		}
		switch w.Tool {
		case "write_file":
			if err := e.sbx.PutFile(ctx, id, clean, []byte(args.Content)); err != nil {
				_ = e.sbx.Destroy(context.Background(), id)
				return nil, "", transientErr("sandbox_unavailable", "replay write_file", err)
			}
			replayed++
		case "delete_file":
			if err := e.sbx.DeleteFile(ctx, id, clean); err != nil {
				_ = e.sbx.Destroy(context.Background(), id)
				return nil, "", transientErr("sandbox_unavailable", "replay delete_file", err)
			}
			replayed++
		}
	}
	if err := e.store.SetRunSandbox(ctx, run.ID, id); err != nil {
		_ = e.sbx.Destroy(context.Background(), id)
		return nil, "", transientErr("internal", "persist sandbox id", err)
	}
	run.SandboxID = &id
	e.audit.Record(ctx, &run.ID, &task.ID, "system", "sandbox.ready", map[string]any{
		"sandbox_id": id, "runtime": e.cfg.SandboxRuntime, "replayed_writes": replayed, "files": len(baseFiles),
	})
	return baseFiles, id, nil
}

func issueGoal(task *store.Task) map[string]any {
	body := task.IssueBody
	if len(body) > 16000 {
		body = policy.Truncate(body, 16000)
	}
	return map[string]any{
		"issue": map[string]any{
			"number": task.IssueNumber, "title": task.IssueTitle, "body": body,
			"url": task.IssueURL, "repo": task.RepoFullName,
		},
	}
}

func (e *Engine) ensurePlan(ctx context.Context, rs *runState) (json.RawMessage, error) {
	art, err := e.store.GetArtifact(ctx, rs.run.ID, store.ArtifactPlan, 0)
	if err != nil {
		return nil, transientErr("internal", "load plan artifact", err)
	}
	if art != nil {
		return json.RawMessage(art.Content), nil
	}
	e.setStep(ctx, rs.run.ID, "planning")
	goal := issueGoal(rs.task)
	goal["base_sha"] = rs.run.BaseSHA
	goal["manifest"] = rs.manifest.Summary()
	raw, err := e.invokeRole(ctx, rs, modelgateway.RoleArchitect, goal)
	if err != nil {
		return nil, err
	}
	if err := validatePlan(raw); err != nil {
		return nil, transientErr("invalid_output", "architect returned an invalid plan: "+err.Error(), nil)
	}
	if err := e.store.PutArtifact(ctx, store.Artifact{RunID: rs.run.ID, TaskID: rs.task.ID, Kind: store.ArtifactPlan, Iteration: 0, Content: raw}); err != nil {
		return nil, transientErr("internal", "persist plan", err)
	}
	e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "agent:architect", "plan.created", map[string]any{
		"summary": policy.Truncate(extractString(raw, "summary"), 300), "risk": extractString(raw, "risk"),
		"planned_files": extractStringSlice(raw, "planned_files"),
	})
	return raw, nil
}

// runBuildLoop alternates Developer and QA until QA passes or iterations are
// exhausted. Each (role, iteration) artifact is a checkpoint: on resume the
// loop skips work whose artifact already exists.
func (e *Engine) runBuildLoop(ctx context.Context, rs *runState, plan json.RawMessage) (bool, json.RawMessage, error) {
	var lastQA json.RawMessage
	for iter := 1; iter <= e.cfg.MaxQAIIterations; iter++ {
		qa, err := e.store.GetArtifact(ctx, rs.run.ID, store.ArtifactQAReport, iter)
		if err != nil {
			return false, nil, transientErr("internal", "load qa artifact", err)
		}
		if qa != nil {
			lastQA = json.RawMessage(qa.Content)
			if extractString(qa.Content, "verdict") == "pass" {
				return true, lastQA, nil
			}
			continue
		}

		dev, err := e.store.GetArtifact(ctx, rs.run.ID, store.ArtifactDeveloperResult, iter)
		if err != nil {
			return false, nil, transientErr("internal", "load developer artifact", err)
		}
		if dev == nil {
			e.setStep(ctx, rs.run.ID, "developing")
			goal := issueGoal(rs.task)
			goal["base_sha"] = rs.run.BaseSHA
			goal["manifest"] = rs.manifest.Summary()
			goal["plan"] = plan
			goal["iteration"] = iter
			goal["qa_feedback"] = nil
			if iter > 1 {
				prev, perr := e.store.GetArtifact(ctx, rs.run.ID, store.ArtifactQAReport, iter-1)
				if perr != nil {
					return false, nil, transientErr("internal", "load previous qa artifact", perr)
				}
				if prev != nil {
					goal["qa_feedback"] = json.RawMessage(prev.Content)
				}
			}
			raw, err := e.invokeRole(ctx, rs, modelgateway.RoleDeveloper, goal)
			if err != nil {
				return false, nil, err
			}
			if err := validateDeveloperResult(raw); err != nil {
				return false, nil, transientErr("invalid_output", "developer returned an invalid result: "+err.Error(), nil)
			}
			if err := e.store.PutArtifact(ctx, store.Artifact{RunID: rs.run.ID, TaskID: rs.task.ID, Kind: store.ArtifactDeveloperResult, Iteration: iter, Content: raw}); err != nil {
				return false, nil, transientErr("internal", "persist developer result", err)
			}
			e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "agent:developer", "development.completed", map[string]any{
				"iteration": iter, "summary": policy.Truncate(extractString(raw, "summary"), 300),
				"files_changed": extractStringSlice(raw, "files_changed"),
			})
			dev = &store.Artifact{Content: raw}
		}

		e.setStep(ctx, rs.run.ID, "reviewing")
		goal := issueGoal(rs.task)
		goal["base_sha"] = rs.run.BaseSHA
		goal["manifest"] = rs.manifest.Summary()
		goal["plan"] = plan
		goal["developer_result"] = json.RawMessage(dev.Content)
		goal["iteration"] = iter
		raw, err := e.invokeRole(ctx, rs, modelgateway.RoleQA, goal)
		if err != nil {
			return false, nil, err
		}
		if err := validateQAReport(raw); err != nil {
			return false, nil, transientErr("invalid_output", "qa returned an invalid report: "+err.Error(), nil)
		}
		if err := e.store.PutArtifact(ctx, store.Artifact{RunID: rs.run.ID, TaskID: rs.task.ID, Kind: store.ArtifactQAReport, Iteration: iter, Content: raw}); err != nil {
			return false, nil, transientErr("internal", "persist qa report", err)
		}
		_ = e.store.SetRunQAIterations(ctx, rs.run.ID, iter)
		verdict := extractString(raw, "verdict")
		e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "agent:qa", "qa.reviewed", map[string]any{
			"iteration": iter, "verdict": verdict, "summary": policy.Truncate(extractString(raw, "summary"), 300),
		})
		lastQA = raw
		if verdict == "pass" {
			return true, lastQA, nil
		}
	}
	return false, lastQA, nil
}

func (e *Engine) evaluate(ctx context.Context, rs *runState) ([]policy.Change, policy.PolicyReport, error) {
	snap, err := e.sbx.Snapshot(ctx, rs.sandboxID, toolsSnapshotMax)
	if err != nil {
		return nil, policy.PolicyReport{}, transientErr("sandbox_unavailable", "snapshot workspace", err)
	}
	changes := policy.ComputeChanges(rs.baseFiles, snap)
	report := policy.Evaluate(rs.manifest, changes)
	type changeSummary struct {
		Path         string `json:"path"`
		Status       string `json:"status"`
		Size         int    `json:"size"`
		AddedLines   int    `json:"added_lines"`
		DeletedLines int    `json:"deleted_lines"`
	}
	summary := make([]changeSummary, 0, len(changes))
	for _, c := range changes {
		summary = append(summary, changeSummary{Path: c.Path, Status: c.Status, Size: c.Size, AddedLines: c.AddedLines, DeletedLines: c.DeletedLines})
	}
	content, err := json.Marshal(map[string]any{"report": report, "changes": summary})
	if err != nil {
		return nil, policy.PolicyReport{}, err
	}
	if err := e.store.PutArtifact(ctx, store.Artifact{RunID: rs.run.ID, TaskID: rs.task.ID, Kind: store.ArtifactPolicyReport, Iteration: 0, Content: content}); err != nil {
		return nil, policy.PolicyReport{}, transientErr("internal", "persist policy report", err)
	}
	e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "system", "policy.evaluated", map[string]any{
		"passed": report.Passed, "files_changed": report.FilesChanged, "lines_changed": report.LinesChanged,
		"violations": report.Violations,
	})
	return changes, report, nil
}

func (e *Engine) roleLimits(role string) agentclient.Limits {
	lim := agentclient.Limits{TimeoutSeconds: int(e.cfg.InvocationTimeout.Seconds())}
	switch role {
	case modelgateway.RoleArchitect:
		lim.MaxTurns, lim.MaxToolCalls = e.cfg.MaxTurnsArchitect, e.cfg.MaxToolCallsArchitect
	case modelgateway.RoleDeveloper:
		lim.MaxTurns, lim.MaxToolCalls = e.cfg.MaxTurnsDeveloper, e.cfg.MaxToolCallsDeveloper
	case modelgateway.RoleQA:
		lim.MaxTurns, lim.MaxToolCalls = e.cfg.MaxTurnsQA, e.cfg.MaxToolCallsQA
	default:
		lim.MaxTurns, lim.MaxToolCalls = 16, 24
	}
	return lim
}

// invokeRole mints a fresh capability token and asks the Python agent runtime
// to perform one role. Errors are classified as terminal or retryable.
func (e *Engine) invokeRole(ctx context.Context, rs *runState, role string, goal map[string]any) (json.RawMessage, error) {
	token, nonce, expiresAt, err := e.tokens.Mint(rs.run.ID.String(), role, e.cfg.TokenTTL)
	if err != nil {
		return nil, transientErr("internal", "mint capability token", err)
	}
	if err := e.store.CreateRunToken(ctx, nonce, rs.run.ID, expiresAt); err != nil {
		return nil, transientErr("internal", "persist capability nonce", err)
	}
	req := agentclient.InvokeRequest{
		InvocationID: uuid.NewString(), RunID: rs.run.ID.String(), TaskID: rs.task.ID.String(),
		Role: role, CapabilityToken: token, Goal: goal, Limits: e.roleLimits(role),
	}
	if e.metrics != nil {
		e.metrics.AgentInvocations.Add(1)
	}
	resp, err := e.invoker.Invoke(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var re *agentclient.RemoteError
		if !errors.As(err, &re) {
			return nil, transientErr("agent_failed", "agent runtime call failed", err)
		}
		e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "system", "agent.failed", map[string]any{
			"role": role, "code": re.Code, "message": policy.Truncate(re.Message, 300), "status": re.StatusCode,
		})
		switch re.Code {
		case "budget_exhausted":
			return nil, terminalErr("budget_exhausted", "model budget or call cap exhausted: "+re.Message, nil)
		case "capability_invalid", "invoke_unauthorized":
			return nil, terminalErr("agent_auth_failed", "agent runtime authentication failed: "+re.Message, nil)
		case "invalid_output", "turn_limit_exceeded", "tool_call_limit_exceeded", "invocation_timeout":
			return nil, transientErr("agent_"+re.Code, re.Message, nil)
		}
		if re.Retryable {
			return nil, transientErr("agent_unavailable", re.Message, nil)
		}
		return nil, terminalErr("agent_"+re.Code, re.Message, nil)
	}
	e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "agent:"+role, "agent.completed", map[string]any{
		"role": role, "turns": resp.Usage.Turns, "tool_calls": resp.Usage.ToolCalls,
	})
	return resp.Artifact, nil
}

// finalizeSuccess revokes capabilities, destroys the sandbox and marks the run
// and task as complete. It is idempotent.
func (e *Engine) finalizeSuccess(run *store.Run, task *store.Task, pr github.PRResult) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = e.store.RevokeRunTokens(ctx, run.ID)
	if run.SandboxID != nil && *run.SandboxID != "" {
		if err := e.sbx.Destroy(ctx, *run.SandboxID); err != nil {
			e.log.Warn("sandbox destroy failed", "run_id", run.ID, "error", err)
		}
	}
	if err := e.store.FinishRun(ctx, e.store.Pool(), run.ID, store.RunSucceeded, "", ""); err != nil {
		e.log.Error("failed to finish run", "run_id", run.ID, "error", err)
	}
	if err := e.store.UpdateTaskStatus(ctx, e.store.Pool(), task.ID, store.TaskPROpened, ""); err != nil {
		e.log.Error("failed to update task status", "task_id", task.ID, "error", err)
	}
	e.audit.Record(ctx, &run.ID, &task.ID, "system", "run.succeeded", map[string]any{
		"pr_number": pr.Number, "pr_url": pr.URL, "head_sha": pr.HeadSHA, "branch": pr.Branch,
	})
	if e.metrics != nil {
		e.metrics.RunsSucceeded.Add(1)
	}
}

// finalizeFailure marks the run and task failed and cleans up resources.
func (e *Engine) finalizeFailure(run *store.Run, task *store.Task, code, msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	msg = policy.Truncate(policy.Redact(msg), 2000)
	reason := code
	if msg != "" {
		reason = fmt.Sprintf("%s: %s", code, msg)
	}
	_ = e.store.RevokeRunTokens(ctx, run.ID)
	if run.SandboxID != nil && *run.SandboxID != "" {
		if err := e.sbx.Destroy(ctx, *run.SandboxID); err != nil {
			e.log.Warn("sandbox destroy failed", "run_id", run.ID, "error", err)
		}
	}
	if err := e.store.FinishRun(ctx, e.store.Pool(), run.ID, store.RunFailed, code, msg); err != nil {
		e.log.Error("failed to finish run", "run_id", run.ID, "error", err)
	}
	if err := e.store.UpdateTaskStatus(ctx, e.store.Pool(), task.ID, store.TaskFailed, policy.Truncate(reason, 2000)); err != nil {
		e.log.Error("failed to mark task failed", "task_id", task.ID, "error", err)
	}
	e.audit.Record(ctx, &run.ID, &task.ID, "system", "run.failed", map[string]any{"code": code, "message": policy.Truncate(msg, 800)})
	if e.metrics != nil {
		e.metrics.RunsFailed.Add(1)
	}
	e.commentOnIssue(ctx, task, fmt.Sprintf("AegisForge could not complete this issue automatically.\n\n**Reason:** `%s` — %s\n\nNo pull request was opened. A maintainer can re-run by removing and re-adding the `aegisforge` label after addressing the problem.", code, policy.Truncate(msg, 500)))
}

func (e *Engine) commentOnIssue(ctx context.Context, task *store.Task, body string) {
	if !e.cfg.GitHubCommentOnIssueUpdate {
		return
	}
	owner, name, err := splitRepo(task.RepoFullName)
	if err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := e.gh.CommentOnIssue(cctx, owner, name, task.IssueNumber, body); err != nil {
		e.log.Warn("issue comment failed", "task_id", task.ID, "error", err)
	}
}

// ---- Artifact validation -------------------------------------------------

func validatePlan(raw []byte) error {
	var p struct {
		Summary            string   `json:"summary"`
		Approach           string   `json:"approach"`
		AcceptanceCriteria []string `json:"acceptance_criteria"`
		PlannedFiles       []string `json:"planned_files"`
		TestPlan           []string `json:"test_plan"`
		Risk               string   `json:"risk"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return errors.New("plan is not valid JSON")
	}
	if strings.TrimSpace(p.Summary) == "" {
		return errors.New("summary is required")
	}
	if strings.TrimSpace(p.Approach) == "" {
		return errors.New("approach is required")
	}
	if len(p.AcceptanceCriteria) == 0 {
		return errors.New("acceptance_criteria must not be empty")
	}
	if len(p.TestPlan) == 0 {
		return errors.New("test_plan must not be empty")
	}
	switch p.Risk {
	case "low", "medium", "high":
	default:
		return errors.New("risk must be low, medium or high")
	}
	return nil
}

func validateDeveloperResult(raw []byte) error {
	var d struct {
		Summary      string   `json:"summary"`
		FilesChanged []string `json:"files_changed"`
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return errors.New("developer result is not valid JSON")
	}
	if strings.TrimSpace(d.Summary) == "" {
		return errors.New("summary is required")
	}
	return nil
}

func validateQAReport(raw []byte) error {
	var q struct {
		Verdict string `json:"verdict"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return errors.New("qa report is not valid JSON")
	}
	if q.Verdict != "pass" && q.Verdict != "fail" {
		return errors.New("verdict must be pass or fail")
	}
	if strings.TrimSpace(q.Summary) == "" {
		return errors.New("summary is required")
	}
	return nil
}

func extractString(raw []byte, key string) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func extractStringSlice(raw []byte, key string) []string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	arr, _ := m[key].([]any)
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
