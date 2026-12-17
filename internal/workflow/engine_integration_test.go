package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/lijowilson/aegisforge-claude/internal/agentclient"
	"github.com/lijowilson/aegisforge-claude/internal/audit"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/testutil"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
)

type scriptedInvoker struct {
	fn func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error)
}

func (s *scriptedInvoker) Invoke(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
	return s.fn(ctx, req)
}

type harness struct {
	t        *testing.T
	cfg      config.Config
	st       *store.Store
	pool     *pgxpool.Pool
	gh       *github.FakeClient
	sbx      *sandbox.MemorySandbox
	broker   *tools.Broker
	engine   *Engine
	river    *river.Client[pgx.Tx]
	manifest policy.Manifest
}

const calcGoWithMultiply = `// Package calc provides small arithmetic helpers.
package calc

// Add returns the sum of a and b.
func Add(a, b int) int { return a + b }

// Multiply returns the product of a and b.
func Multiply(a, b int) int { return a * b }
`

const validPlan = `{"summary":"Add Multiply to calc","approach":"Append Multiply and tests.","acceptance_criteria":["Multiply exists","tests pass"],"planned_files":["calc/calc.go","calc/calc_test.go"],"test_plan":["go test ./..."],"risk":"low"}`
const validDev = `{"summary":"Implemented Multiply with tests.","files_changed":["calc/calc.go","calc/calc_test.go"],"notes":"done"}`
const passQA = `{"verdict":"pass","summary":"All checks pass.","checks":[{"name":"go test","status":"pass","details":"exit 0"}],"findings":[],"tests_run":[{"argv":["go","test","./..."],"exit_code":0,"summary":"ok"}]}`
const failQA = `{"verdict":"fail","summary":"Tests fail.","checks":[{"name":"go test","status":"fail","details":"exit 1"}],"findings":["go test fails"],"tests_run":[]}`

func newHarness(t *testing.T, invoker agentclient.Invoker, mutate func(*config.Config)) *harness {
	t.Helper()
	pool, st := testutil.OpenTestStore(t)
	fixtureDir, err := filepath.Abs("../../fixtures/e2e-repo")
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := readFixture(filepath.Join(fixtureDir, "aegisforge.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := policy.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatalf("parse fixture manifest: %v", err)
	}
	cfg := config.Config{
		Env: "dev", RunBudgetUSD: 1.0, MaxModelCallsPerRun: 20, DailyBudgetUSD: 10,
		MaxTasksPerActorPerHour: 5, MaxConcurrentRunsPerRepo: 1, MaxConcurrentRuns: 2,
		MaxQAIIterations: 2, RunTimeout: 60 * time.Second,
		MaxTurnsArchitect: 8, MaxTurnsDeveloper: 16, MaxTurnsQA: 12,
		MaxToolCallsArchitect: 10, MaxToolCallsDeveloper: 30, MaxToolCallsQA: 20,
		InvocationTimeout: 30 * time.Second, TokenTTL: 5 * time.Minute,
		SandboxImage: "unused", GitHubCommentOnIssueUpdate: true, ModelProvider: "fake",
	}
	if mutate != nil {
		mutate(&cfg)
	}
	gh := github.NewFake([]github.FakeSpec{{FullName: "fixture/app", Dir: fixtureDir, DefaultBranch: "main"}}, "write")
	_, _ = st.UpsertRepo(context.Background(), "fixture/app", "aegisforge", "main")
	sbx := sandbox.NewMemorySandbox()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := metrics.New()
	broker := tools.NewBroker(sbx, st, m)
	tokens := policy.NewTokenManager("integration-test-secret")
	rec := audit.New(st, log)
	engine := NewEngine(cfg, st, gh, invoker, sbx, tokens, rec, m, log)
	workers := river.NewWorkers()
	river.AddWorker(workers, &RunWorker{Engine: engine})
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:  map[string]river.QueueConfig{QueueRuns: {MaxWorkers: 2}},
		Workers: workers,
	})
	if err != nil {
		t.Fatal(err)
	}
	engine.SetRiver(rc)
	ctx, cancel := context.WithCancel(context.Background())
	if err := rc.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		_ = rc.Stop(sctx)
	})
	return &harness{t: t, cfg: cfg, st: st, pool: pool, gh: gh, sbx: sbx, broker: broker, engine: engine, river: rc, manifest: manifest}
}

func readFixture(path string) ([]byte, error) {
	f, err := openFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (h *harness) submit() (*store.Task, *store.Run) {
	h.t.Helper()
	task, run, err := h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 1, IssueTitle: "Add a Multiply function to package calc",
		IssueBody: "Please add Multiply.", IssueURL: "https://github.example/fixture/app/issues/1",
		RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		h.t.Fatalf("SubmitIssue: %v", err)
	}
	return task, run
}

func (h *harness) waitTerminal(taskID interface{ String() string }, timeout time.Duration) *store.Task {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var last store.Task
	for time.Now().Before(deadline) {
		task, err := h.st.GetTask(context.Background(), mustUUID(taskID.String()))
		if err != nil {
			h.t.Fatalf("GetTask: %v", err)
		}
		last = *task
		if task.Status != store.TaskQueued && task.Status != store.TaskRunning {
			return task
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for task; last status=%s reason=%s", last.Status, last.StatusReason)
	return nil
}

func (h *harness) auditActions(runID string) []string {
	events, err := h.st.ListAudit(context.Background(), mustUUIDPtr(runID), nil, 0)
	if err != nil {
		h.t.Fatalf("ListAudit: %v", err)
	}
	actions := make([]string, 0, len(events))
	for _, ev := range events {
		actions = append(actions, ev.Action)
	}
	return actions
}

func artifactJSON(name string) agentclient.InvokeResponse {
	return agentclient.InvokeResponse{Artifact: json.RawMessage(name), Usage: agentclient.Usage{Turns: 2, ToolCalls: 2}}
}

// happyInvoker scripts the three roles. For developer it performs real tool
// executions through the Go broker so the writes are recorded for replay.
func happyInvoker(h *harness) *scriptedInvoker {
	return &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		runID := mustUUID(req.RunID)
		switch req.Role {
		case "architect":
			return artifactJSON(validPlan), nil
		case "developer":
			for path, content := range map[string]string{"calc/calc.go": calcGoWithMultiply, "calc/calc_test.go": "package calc\n// Multiply tests\n"} {
				args, _ := json.Marshal(map[string]string{"path": path, "content": content})
				res := h.broker.Execute(ctx, tools.Call{RunID: runID, SandboxID: req.RunID, Role: "developer", Manifest: h.manifest, Tool: "write_file", Arguments: args})
				if !res.OK {
					return agentclient.InvokeResponse{}, fmt.Errorf("tool write failed: %+v", res.Error)
				}
			}
			return artifactJSON(validDev), nil
		case "qa":
			data, err := h.sbx.GetFile(ctx, req.RunID, "calc/calc.go")
			if err != nil || !strings.Contains(string(data), "func Multiply") {
				return artifactJSON(failQA), nil
			}
			return artifactJSON(passQA), nil
		default:
			return agentclient.InvokeResponse{}, fmt.Errorf("unexpected role %q", req.Role)
		}
	}}
}

func TestEngineHappyPathOpensScopedPR(t *testing.T) {
	h := &harness{}
	h = newHarness(t, nil, nil)
	h.engine.invoker = happyInvoker(h)
	task, run := h.submit()
	final := h.waitTerminal(task.ID, 15*time.Second)
	if final.Status != store.TaskPROpened {
		t.Fatalf("task status = %s (%s), want pr_opened", final.Status, final.StatusReason)
	}
	prs := h.gh.PullRequests()
	if len(prs) != 1 {
		t.Fatalf("expected 1 PR, got %d", len(prs))
	}
	pr := prs[0]
	if pr.Repo != "fixture/app" || pr.BaseRef != "main" || !strings.HasPrefix(pr.Branch, "aegisforge/issue-1-") {
		t.Errorf("PR metadata wrong: %+v", pr)
	}
	if strings.Join(pr.Files, ",") != "calc/calc.go,calc/calc_test.go" {
		t.Errorf("PR files wrong: %v", pr.Files)
	}
	for _, want := range []string{"Human oversight required", "Closes [#1]", "QA review", "PASS", "Automated policy gate", "needs-human-review"} {
		found := strings.Contains(pr.Body, want) || contains(pr.Labels, want)
		if want == "Closes [#1]" {
			found = strings.Contains(pr.Body, "Closes [#1](https://github.example/fixture/app/issues/1)") || strings.Contains(pr.Body, "Closes [#1]")
		}
		if !found {
			t.Errorf("PR missing %q", want)
		}
	}
	if final.PRNumber == nil || *final.PRNumber != pr.Number || final.HeadSHA == nil || *final.HeadSHA != pr.HeadSHA {
		t.Errorf("task PR fields wrong: %+v", final)
	}
	// Artifacts.
	for _, kind := range []string{store.ArtifactPlan, store.ArtifactDeveloperResult, store.ArtifactQAReport, store.ArtifactPolicyReport, store.ArtifactPR} {
		art, err := h.st.GetArtifact(context.Background(), run.ID, kind, map[string]int{store.ArtifactPlan: 0, store.ArtifactDeveloperResult: 1, store.ArtifactQAReport: 1, store.ArtifactPolicyReport: 0, store.ArtifactPR: 0}[kind])
		if err != nil || art == nil {
			t.Errorf("missing artifact %s (err=%v)", kind, err)
		}
	}
	// Audit trail.
	actions := strings.Join(h.auditActions(run.ID.String()), ",")
	for _, want := range []string{"task.created", "run.started", "sandbox.ready", "plan.created", "development.completed", "qa.reviewed", "policy.evaluated", "pr.opened", "run.succeeded"} {
		if !strings.Contains(actions, want) {
			t.Errorf("audit trail missing %s: %s", want, actions)
		}
	}
	// Tool invocations were recorded for the developer writes.
	var toolCount int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM tool_invocations WHERE run_id=$1 AND tool='write_file' AND ok`, run.ID).Scan(&toolCount); err != nil {
		t.Fatal(err)
	}
	if toolCount != 2 {
		t.Errorf("recorded write_file invocations = %d, want 2", toolCount)
	}
	// Capability tokens are revoked and the sandbox is destroyed.
	var active int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM run_tokens WHERE run_id=$1 AND revoked_at IS NULL`, run.ID).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Errorf("%d capability tokens still active after run", active)
	}
	if len(h.sbx.Destroyed) != 1 || h.sbx.Destroyed[0] != run.ID.String() {
		t.Errorf("sandbox not destroyed: %v", h.sbx.Destroyed)
	}
	// Comments on the issue: queued? (manual submit doesn't comment on start) → PR comment + none else.
	comments := h.gh.Comments("fixture/app", 1)
	joined := strings.Join(comments, "\n")
	if !strings.Contains(joined, "opened pull request") || !strings.Contains(joined, "human review") {
		t.Errorf("issue comments missing PR notice: %q", joined)
	}
	// Run accounting.
	finalRun, _ := h.st.GetRun(context.Background(), run.ID)
	if finalRun.Status != store.RunSucceeded || finalRun.ErrorCode != nil {
		t.Errorf("run not succeeded: %+v", finalRun)
	}
}

func TestEnginePolicyGateBlocksProtectedPaths(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.engine.invoker = &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		switch req.Role {
		case "architect":
			return artifactJSON(validPlan), nil
		case "developer":
			args, _ := json.Marshal(map[string]string{"path": "README.md", "content": "# changed\n"})
			res := h.broker.Execute(ctx, tools.Call{RunID: mustUUID(req.RunID), SandboxID: req.RunID, Role: "developer", Manifest: h.manifest, Tool: "write_file", Arguments: args})
			if !res.OK {
				t.Fatalf("write failed: %+v", res.Error)
			}
			// Attempt to sneak a protected file in directly (bypassing the
			// broker, as a malicious tool implementation might). The diff gate
			// must still catch it.
			_ = h.sbx.PutFile(ctx, req.RunID, ".github/workflows/ci.yml", []byte("name: pwn\n"))
			return artifactJSON(validDev), nil
		case "qa":
			return artifactJSON(passQA), nil
		}
		return agentclient.InvokeResponse{}, fmt.Errorf("unexpected role")
	}}
	task, run := h.submit()
	final := h.waitTerminal(task.ID, 15*time.Second)
	if final.Status != store.TaskFailed {
		t.Fatalf("task status = %s, want failed", final.Status)
	}
	if !strings.HasPrefix(final.StatusReason, "policy_violation") || !strings.Contains(final.StatusReason, ".github/workflows/ci.yml") {
		t.Errorf("failure reason wrong: %q", final.StatusReason)
	}
	if len(h.gh.PullRequests()) != 0 {
		t.Fatal("no PR may be opened when the policy gate fails")
	}
	art, _ := h.st.GetArtifact(context.Background(), run.ID, store.ArtifactPolicyReport, 0)
	if art == nil {
		t.Fatal("policy report artifact missing")
	}
	var reportArt struct {
		Report struct {
			Passed     bool     `json:"passed"`
			Violations []string `json:"violations"`
		} `json:"report"`
	}
	if err := json.Unmarshal(art.Content, &reportArt); err != nil || reportArt.Report.Passed || len(reportArt.Report.Violations) == 0 {
		t.Errorf("policy report artifact wrong: %s", string(art.Content))
	}
	finalRun, _ := h.st.GetRun(context.Background(), run.ID)
	if finalRun.Status != store.RunFailed || finalRun.ErrorCode == nil || *finalRun.ErrorCode != "policy_violation" {
		t.Errorf("run state wrong: %+v", finalRun)
	}
	if len(h.sbx.Destroyed) != 1 {
		t.Errorf("sandbox not destroyed after failure: %v", h.sbx.Destroyed)
	}
	comments := strings.Join(h.gh.Comments("fixture/app", 1), "\n")
	if !strings.Contains(comments, "No pull request was opened") {
		t.Errorf("failure comment missing: %q", comments)
	}
	// Audit event for the policy evaluation records the violation.
	actions := strings.Join(h.auditActions(run.ID.String()), ",")
	if !strings.Contains(actions, "policy.evaluated") || !strings.Contains(actions, "run.failed") {
		t.Errorf("audit missing failure events: %s", actions)
	}
}

func TestEngineQAFailureEndsWithoutPR(t *testing.T) {
	h := newHarness(t, nil, func(c *config.Config) { c.MaxQAIIterations = 1 })
	var devCalls, qaCalls int
	var mu sync.Mutex
	h.engine.invoker = &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Role {
		case "architect":
			return artifactJSON(validPlan), nil
		case "developer":
			devCalls++
			return artifactJSON(validDev), nil
		case "qa":
			qaCalls++
			return artifactJSON(failQA), nil
		}
		return agentclient.InvokeResponse{}, fmt.Errorf("unexpected role")
	}}
	task, run := h.submit()
	final := h.waitTerminal(task.ID, 15*time.Second)
	if final.Status != store.TaskFailed || !strings.HasPrefix(final.StatusReason, "qa_failed") {
		t.Fatalf("task = %s (%s), want qa_failed", final.Status, final.StatusReason)
	}
	if devCalls != 1 || qaCalls != 1 {
		t.Errorf("expected 1 developer and 1 QA invocation, got %d/%d", devCalls, qaCalls)
	}
	if len(h.gh.PullRequests()) != 0 {
		t.Fatal("no PR may be opened when QA fails")
	}
	finalRun, _ := h.st.GetRun(context.Background(), run.ID)
	if finalRun.ErrorCode == nil || *finalRun.ErrorCode != "qa_failed" || !strings.Contains(*finalRun.ErrorMessage, "Tests fail") {
		t.Errorf("run error wrong: %+v", finalRun)
	}
}

func TestEngineQAFailureThenPassOnSecondIteration(t *testing.T) {
	h := newHarness(t, nil, nil)
	var mu sync.Mutex
	qaCalls := 0
	var devFeedbacks []string
	h.engine.invoker = &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		switch req.Role {
		case "architect":
			return artifactJSON(validPlan), nil
		case "developer":
			goal := req.Goal.(map[string]any)
			if goal["iteration"].(int) == 2 {
				if fb, ok := goal["qa_feedback"].(map[string]any); ok {
					devFeedbacks = append(devFeedbacks, fmt.Sprint(fb["summary"]))
				} else if raw, ok := goal["qa_feedback"].(json.RawMessage); ok {
					devFeedbacks = append(devFeedbacks, extractString(raw, "summary"))
				}
			}
			args, _ := json.Marshal(map[string]string{"path": "calc/calc.go", "content": calcGoWithMultiply})
			res := h.broker.Execute(ctx, tools.Call{RunID: mustUUID(req.RunID), SandboxID: req.RunID, Role: "developer", Manifest: h.manifest, Tool: "write_file", Arguments: args})
			if !res.OK {
				t.Fatalf("write failed: %+v", res.Error)
			}
			return artifactJSON(validDev), nil
		case "qa":
			qaCalls++
			if qaCalls == 1 {
				return artifactJSON(failQA), nil
			}
			return artifactJSON(passQA), nil
		}
		return agentclient.InvokeResponse{}, fmt.Errorf("unexpected role")
	}}
	task, _ := h.submit()
	final := h.waitTerminal(task.ID, 15*time.Second)
	if final.Status != store.TaskPROpened {
		t.Fatalf("task = %s (%s), want pr_opened", final.Status, final.StatusReason)
	}
	if qaCalls != 2 {
		t.Errorf("qa calls = %d, want 2", qaCalls)
	}
	if len(devFeedbacks) != 1 || !strings.Contains(devFeedbacks[0], "Tests fail") {
		t.Errorf("second developer iteration did not receive QA feedback: %v", devFeedbacks)
	}
	if len(h.gh.PullRequests()) != 1 {
		t.Errorf("expected 1 PR, got %d", len(h.gh.PullRequests()))
	}
}

// TestEngineResumesAfterCrashWithSandboxReplay destroys the sandbox mid-run and
// fails the QA invocation with a retryable error; River retries the job, the
// engine recreates the sandbox, replays the recorded writes, and QA sees the
// replayed workspace.
func TestEngineResumesAfterCrashWithSandboxReplay(t *testing.T) {
	h := newHarness(t, nil, nil)
	var mu sync.Mutex
	qaCalls := 0
	sawReplayed := false
	h.engine.invoker = &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		runID := mustUUID(req.RunID)
		switch req.Role {
		case "architect":
			return artifactJSON(validPlan), nil
		case "developer":
			for path, content := range map[string]string{"calc/calc.go": calcGoWithMultiply, "calc/calc_test.go": "package calc\n// replayed\n"} {
				args, _ := json.Marshal(map[string]string{"path": path, "content": content})
				res := h.broker.Execute(ctx, tools.Call{RunID: runID, SandboxID: req.RunID, Role: "developer", Manifest: h.manifest, Tool: "write_file", Arguments: args})
				if !res.OK {
					return agentclient.InvokeResponse{}, fmt.Errorf("tool write failed: %+v", res.Error)
				}
			}
			return artifactJSON(validDev), nil
		case "qa":
			mu.Lock()
			qaCalls++
			call := qaCalls
			mu.Unlock()
			if call == 1 {
				// Simulate the sandbox dying mid-run.
				_ = h.sbx.Destroy(ctx, req.RunID)
				return agentclient.InvokeResponse{}, &agentclient.RemoteError{StatusCode: 503, Code: "infra_error", Message: "simulated sandbox crash", Retryable: true}
			}
			data, err := h.sbx.GetFile(ctx, req.RunID, "calc/calc.go")
			testData, err2 := h.sbx.GetFile(ctx, req.RunID, "calc/calc_test.go")
			if err == nil && err2 == nil && strings.Contains(string(data), "func Multiply") && strings.Contains(string(testData), "replayed") {
				sawReplayed = true
				return artifactJSON(passQA), nil
			}
			return artifactJSON(failQA), nil
		}
		return agentclient.InvokeResponse{}, fmt.Errorf("unexpected role")
	}}
	task, run := h.submit()
	final := h.waitTerminal(task.ID, 25*time.Second)
	if final.Status != store.TaskPROpened {
		t.Fatalf("task = %s (%s), want pr_opened after resume", final.Status, final.StatusReason)
	}
	if qaCalls != 2 {
		t.Errorf("qa calls = %d, want 2 (one failed attempt + one after replay)", qaCalls)
	}
	if !sawReplayed {
		t.Error("QA did not observe the replayed workspace after the sandbox was recreated")
	}
	actions := strings.Join(h.auditActions(run.ID.String()), ",")
	if !strings.Contains(actions, "run.attempt_failed") {
		t.Errorf("audit trail missing run.attempt_failed: %s", actions)
	}
	// Ensure the plan artifact was reused rather than recomputed: the fake
	// invoker does not count architect calls, so assert via artifacts/audit.
	events, _ := h.st.ListAudit(context.Background(), &run.ID, nil, 0)
	planEvents := 0
	for _, ev := range events {
		if ev.Action == "plan.created" {
			planEvents++
		}
	}
	if planEvents != 1 {
		t.Errorf("plan.created recorded %d times, want 1 (checkpoint must be reused)", planEvents)
	}
}

func TestEngineBudgetExhaustionIsTerminal(t *testing.T) {
	h := newHarness(t, nil, nil)
	h.engine.invoker = &scriptedInvoker{fn: func(ctx context.Context, req agentclient.InvokeRequest) (agentclient.InvokeResponse, error) {
		return agentclient.InvokeResponse{}, &agentclient.RemoteError{StatusCode: 402, Code: "budget_exhausted", Message: "model call cap reached", Retryable: false}
	}}
	task, run := h.submit()
	final := h.waitTerminal(task.ID, 15*time.Second)
	if final.Status != store.TaskFailed || !strings.HasPrefix(final.StatusReason, "budget_exhausted") {
		t.Fatalf("task = %s (%s), want budget_exhausted failure", final.Status, final.StatusReason)
	}
	finalRun, _ := h.st.GetRun(context.Background(), run.ID)
	if finalRun.ErrorCode == nil || *finalRun.ErrorCode != "budget_exhausted" {
		t.Errorf("run error code wrong: %+v", finalRun)
	}
	if len(h.gh.PullRequests()) != 0 {
		t.Fatal("no PR on budget exhaustion")
	}
}

func TestEngineRateLimitsAndDuplicateIngest(t *testing.T) {
	h := newHarness(t, nil, func(c *config.Config) { c.MaxTasksPerActorPerHour = 1; c.MaxConcurrentRunsPerRepo = 1 })
	h.engine.invoker = happyInvoker(h)
	// First submission is accepted.
	task1, _ := h.submit()
	// Same issue while active → ErrActiveTaskExists.
	_, _, err := h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 1, IssueTitle: "dup", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != ErrActiveTaskExists {
		t.Errorf("duplicate active issue: got %v, want ErrActiveTaskExists", err)
	}
	// Different issue but same actor at limit → rate limited.
	_, _, err = h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 2, IssueTitle: "second", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != ErrActorRateLimited {
		t.Errorf("actor rate limit: got %v, want ErrActorRateLimited", err)
	}
	// Different actor: repo is busy or global capacity reached.
	_, _, err = h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 3, IssueTitle: "third", RequestedBy: "bob", Source: "manual", BaseRef: "main",
	})
	if err != ErrRepoBusy {
		t.Errorf("repo concurrency limit: got %v, want ErrRepoBusy", err)
	}
	// Non-allowlisted repo.
	_, _, err = h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "other/repo", IssueNumber: 1, IssueTitle: "nope", RequestedBy: "carol", Source: "manual", BaseRef: "main",
	})
	if err != ErrRepoNotAllowed {
		t.Errorf("non-allowlisted repo: got %v, want ErrRepoNotAllowed", err)
	}
	final := h.waitTerminal(task1.ID, 15*time.Second)
	if final.Status != store.TaskPROpened {
		t.Fatalf("first task = %s (%s), want pr_opened", final.Status, final.StatusReason)
	}
	// Once the first task is finished, the same issue can be re-run.
	task2, _, err := h.engine.SubmitIssue(context.Background(), SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 1, IssueTitle: "re-run", RequestedBy: "bob", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		t.Fatalf("re-run after terminal state should be allowed: %v", err)
	}
	final2 := h.waitTerminal(task2.ID, 15*time.Second)
	if final2.Status != store.TaskPROpened {
		t.Fatalf("second task = %s (%s), want pr_opened", final2.Status, final2.StatusReason)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
