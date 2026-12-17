package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/lijowilson/aegisforge-claude/internal/adminauth"
	"github.com/lijowilson/aegisforge-claude/internal/agentclient"
	"github.com/lijowilson/aegisforge-claude/internal/api"
	"github.com/lijowilson/aegisforge-claude/internal/audit"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
	"github.com/lijowilson/aegisforge-claude/internal/settings"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/testutil"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
	"github.com/lijowilson/aegisforge-claude/internal/workflow"
)

type apiHarness struct {
	cfg      config.Config
	st       *store.Store
	gh       *github.FakeClient
	sbx      *sandbox.MemorySandbox
	tokens   *policy.TokenManager
	engine   *workflow.Engine
	pub      http.Handler
	internal http.Handler
	pool     *pgxpool.Pool
	gateway  *modelgateway.Gateway
	settings *settings.Service
	auth     *adminauth.Authenticator
}

func newAPIHarness(t *testing.T) *apiHarness {
	t.Helper()
	pool, st := testutil.OpenTestStore(t)
	fixtureDir, err := filepath.Abs("../../fixtures/e2e-repo")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Env: "dev", AdminToken: "admin-token", InternalSecret: "internal-secret", WebhookSecret: "webhook-secret",
		TriggerLabelDefault: "aegisforge", MinTriggerPermission: "write", GitHubMode: "fake",
		ModelProvider: "fake", ModelArchitect: "fake/a", ModelDeveloper: "fake/d", ModelQA: "fake/q",
		RunBudgetUSD: 1.0, MaxModelCallsPerRun: 10, DailyBudgetUSD: 10, MaxTasksPerActorPerHour: 5,
		MaxConcurrentRunsPerRepo: 1, MaxConcurrentRuns: 2, MaxQAIIterations: 2, RunTimeout: time.Minute,
		MaxTurnsArchitect: 8, MaxTurnsDeveloper: 16, MaxTurnsQA: 12, MaxToolCallsArchitect: 10,
		MaxToolCallsDeveloper: 30, MaxToolCallsQA: 20, InvocationTimeout: 30 * time.Second,
		TokenTTL: 5 * time.Minute, SandboxImage: "unused", GitHubCommentOnIssueUpdate: true,
	}
	gh := github.NewFake([]github.FakeSpec{{FullName: "fixture/app", Dir: fixtureDir, DefaultBranch: "main"}}, "write")
	if _, err := st.UpsertRepo(context.Background(), "fixture/app", "aegisforge", "main"); err != nil {
		t.Fatal(err)
	}
	sbx := sandbox.NewMemorySandbox()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	m := metrics.New()
	broker := tools.NewBroker(sbx, st, m)
	tokens := policy.NewTokenManager(cfg.InternalSecret)
	rec := audit.New(st, log)
	invoker := agentclient.New("http://127.0.0.1:1", cfg.InternalSecret) // never called in these tests
	engine := workflow.NewEngine(cfg, st, gh, invoker, sbx, tokens, rec, m, log)
	workers := river.NewWorkers()
	river.AddWorker(workers, &workflow.RunWorker{Engine: engine})
	rc, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Workers: workers}) // insert-only
	if err != nil {
		t.Fatal(err)
	}
	engine.SetRiver(rc)

	script := map[string][]modelgateway.FakeTurn{
		"architect": {{ToolCalls: []modelgateway.FakeToolCall{{Name: "submit_result", Arguments: json.RawMessage(`{"summary":"s","approach":"a","acceptance_criteria":["c"],"test_plan":["t"],"risk":"low"}`)}}}},
	}
	provider := modelgateway.NewFakeProviderFromScript(script)
	prices, _ := modelgateway.LoadPriceTable("")
	gateway := modelgateway.NewGateway(provider, st, m, log, prices, modelgateway.Config{
		Models:         map[string]string{"architect": "fake/a", "developer": "fake/d", "qa": "fake/q"},
		DailyBudgetUSD: 10,
	})
	cipher, err := settings.NewCipher(settings.DeriveDevKey(cfg.InternalSecret))
	if err != nil {
		t.Fatal(err)
	}
	factory := func(name, baseURL, apiKey string) (modelgateway.Provider, error) {
		switch name {
		case "fake":
			return provider, nil
		default:
			return modelgateway.NewOpenAICompatProvider(name, baseURL, apiKey, 5*time.Second, "", ""), nil
		}
	}
	settingsSvc := settings.NewService(cfg, st, cipher, gateway, factory, rec, log)
	if err := settingsSvc.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	auth, err := adminauth.New(adminauth.Options{
		Username: "admin", Password: "test-admin-password-123", BcryptCost: 4,
		SessionTTL: time.Hour, IdleTimeout: 10 * time.Minute, MaxAttempts: 3, Window: time.Minute,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	srv := api.NewServer(cfg, st, engine, broker, gateway, gh, gh, tokens, auth, settingsSvc, m, log)
	return &apiHarness{cfg: cfg, st: st, gh: gh, sbx: sbx, tokens: tokens, engine: engine, pub: srv.PublicHandler(), internal: srv.InternalHandler(), pool: pool, gateway: gateway, settings: settingsSvc, auth: auth}
}

type webhookIssue struct {
	Number int
	Title  string
	Labels []string
	IsPR   bool
}

func (h *apiHarness) webhook(t *testing.T, event, delivery, action string, iss webhookIssue, label, repo, sender, senderType string, sigOverride string) *httptest.ResponseRecorder {
	t.Helper()
	labels := make([]map[string]string, 0, len(iss.Labels))
	for _, l := range iss.Labels {
		labels = append(labels, map[string]string{"name": l})
	}
	payload := map[string]any{
		"action": action,
		"issue": map[string]any{
			"number": iss.Number, "title": iss.Title, "body": "issue body", "html_url": fmt.Sprintf("https://github.example/%s/issues/%d", repo, iss.Number),
			"labels": labels,
		},
		"repository": map[string]any{"full_name": repo, "default_branch": "main"},
		"sender":     map[string]any{"login": sender, "type": senderType},
	}
	if label != "" {
		payload["label"] = map[string]string{"name": label}
	}
	if iss.IsPR {
		payload["issue"].(map[string]any)["pull_request"] = map[string]string{"url": "https://api.github.example/pulls/1"}
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	sig := github.SignWebhookPayload(h.cfg.WebhookSecret, body)
	if sigOverride != "" {
		sig = sigOverride
	}
	req.Header.Set("X-Hub-Signature-256", sig)
	rec := httptest.NewRecorder()
	h.pub.ServeHTTP(rec, req)
	return rec
}

func (h *apiHarness) countTasks(t *testing.T) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM tasks`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWebhookSecurityAndTriggering(t *testing.T) {
	h := newAPIHarness(t)
	alice := webhookIssue{Number: 1, Title: "Add Multiply", Labels: []string{"aegisforge"}}

	// 1. Invalid signature.
	rec := h.webhook(t, "issues", uuid.NewString(), "opened", alice, "", "fixture/app", "alice", "User", "sha256=deadbeef")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("bad signature: status %d, want 401", rec.Code)
	}

	// 2. Missing trigger label.
	rec = h.webhook(t, "issues", uuid.NewString(), "opened", webhookIssue{Number: 1, Title: "x"}, "", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "ignored") {
		t.Errorf("missing label: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Bot sender.
	rec = h.webhook(t, "issues", uuid.NewString(), "opened", alice, "", "fixture/app", "dependabot[bot]", "Bot", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "bot") {
		t.Errorf("bot sender: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Pull request payloads are never treated as issues.
	rec = h.webhook(t, "issues", uuid.NewString(), "opened", webhookIssue{Number: 1, Title: "pr", Labels: []string{"aegisforge"}, IsPR: true}, "", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "pull request") {
		t.Errorf("PR payload: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Non-allowlisted repo.
	rec = h.webhook(t, "issues", uuid.NewString(), "opened", webhookIssue{Number: 5, Title: "x", Labels: []string{"aegisforge"}}, "", "evil/repo", "alice", "User", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "not allowlisted") {
		t.Errorf("non-allowlisted repo: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Actor without write permission.
	h.gh.SetPermission("fixture/app", "mallory", "read")
	rec = h.webhook(t, "issues", uuid.NewString(), "labeled", webhookIssue{Number: 1, Title: "x"}, "aegisforge", "fixture/app", "mallory", "User", "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("low-permission actor: %d %s", rec.Code, rec.Body.String())
	}

	// 7. Unsupported event type.
	rec = h.webhook(t, "push", uuid.NewString(), "", alice, "", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "unsupported event") {
		t.Errorf("push event: %d %s", rec.Code, rec.Body.String())
	}
	if n := h.countTasks(t); n != 0 {
		t.Fatalf("no task should exist yet, found %d", n)
	}

	// 8. Valid trigger: opened issue with label by an authorized human.
	delivery := uuid.NewString()
	rec = h.webhook(t, "issues", delivery, "opened", alice, "", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid webhook: %d %s", rec.Code, rec.Body.String())
	}
	var queued struct {
		Status string `json:"status"`
		TaskID string `json:"task_id"`
		RunID  string `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queued); err != nil || queued.Status != "queued" || queued.TaskID == "" || queued.RunID == "" {
		t.Fatalf("unexpected response: %s", rec.Body.String())
	}
	if n := h.countTasks(t); n != 1 {
		t.Fatalf("expected 1 task, got %d", n)
	}
	taskID := uuid.MustParse(queued.TaskID)
	task, err := h.st.GetTask(context.Background(), taskID)
	expectedSHA, _ := h.gh.GetRef(context.Background(), "fixture", "app", "main")
	if err != nil || task.Status != store.TaskQueued || task.RequestedBy != "alice" || task.Source != "github" || task.BaseSHA != expectedSHA {
		t.Fatalf("task wrong: %+v %v", task, err)
	}
	comments := strings.Join(h.gh.Comments("fixture/app", 1), "\n")
	if !strings.Contains(comments, "AegisForge accepted this issue") || !strings.Contains(comments, "never merges") {
		t.Errorf("acceptance comment missing: %q", comments)
	}

	// 9. Duplicate delivery is ignored (idempotent).
	rec = h.webhook(t, "issues", delivery, "opened", alice, "", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Errorf("duplicate delivery: %d %s", rec.Code, rec.Body.String())
	}

	// 10. A new delivery for the same active issue is ignored.
	rec = h.webhook(t, "issues", uuid.NewString(), "labeled", webhookIssue{Number: 1, Title: "x"}, "aegisforge", "fixture/app", "alice", "User", "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "active task") {
		t.Errorf("active-task dedupe: %d %s", rec.Code, rec.Body.String())
	}
	if n := h.countTasks(t); n != 1 {
		t.Fatalf("expected still 1 task, got %d", n)
	}

	// 11. Audit trail recorded the rejection and creation events.
	events, _ := h.st.ListAudit(context.Background(), nil, nil, 0)
	var actions []string
	for _, ev := range events {
		actions = append(actions, ev.Action)
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"webhook.signature_invalid", "webhook.actor_rejected", "task.created", "run.queued"} {
		if !strings.Contains(joined, want) {
			t.Errorf("audit events missing %s: %s", want, joined)
		}
	}
}

func TestAdminAPIAuthAndEndpoints(t *testing.T) {
	h := newAPIHarness(t)
	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.pub.ServeHTTP(rec, req)
		return rec
	}
	// Create a task through the admin API (fake mode with inline issue).
	rec := do(http.MethodPost, "/api/v1/tasks", "", `{"repo":"fixture/app","issue_number":1}`)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("admin without token: %d, want 401", rec.Code)
	}
	rec = do(http.MethodPost, "/api/v1/tasks", "wrong-token", `{"repo":"fixture/app","issue_number":1}`)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("admin with wrong token: %d, want 401", rec.Code)
	}
	rec = do(http.MethodPost, "/api/v1/tasks", h.cfg.AdminToken, `{"repo":"fixture/app","issue_number":1,"title":"Add Multiply","body":"please"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("admin create task: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		TaskID string `json:"task_id"`
		RunID  string `json:"run_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)

	// Second task for the same repo is rejected while the first is active (429 busy).
	rec = do(http.MethodPost, "/api/v1/tasks", h.cfg.AdminToken, `{"repo":"fixture/app","issue_number":2,"title":"Other","body":"x"}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("repo busy: %d %s, want 429", rec.Code, rec.Body.String())
	}

	// Run read endpoint.
	rec = do(http.MethodGet, "/api/v1/runs/"+created.RunID, "", "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("run without token: %d", rec.Code)
	}
	rec = do(http.MethodGet, "/api/v1/runs/"+created.RunID, h.cfg.AdminToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get run: %d %s", rec.Code, rec.Body.String())
	}
	var runResp struct {
		Run struct {
			Status string `json:"status"`
		} `json:"run"`
		Task struct {
			IssueNumber int `json:"issue_number"`
		} `json:"task"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runResp)
	if runResp.Run.Status != store.RunQueued || runResp.Task.IssueNumber != 1 {
		t.Errorf("run response wrong: %s", rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/v1/runs/"+created.RunID+"/artifacts", h.cfg.AdminToken, "")
	if rec.Code != http.StatusOK {
		t.Errorf("artifacts: %d", rec.Code)
	}
	rec = do(http.MethodGet, "/api/v1/runs/"+created.RunID+"/audit", h.cfg.AdminToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "task.created") {
		t.Errorf("audit: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(http.MethodGet, "/api/v1/pull-requests", h.cfg.AdminToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pull_requests":[]`) {
		t.Errorf("pull requests: %d %s", rec.Code, rec.Body.String())
	}
	// Invalid repo name → 422.
	rec = do(http.MethodPost, "/api/v1/tasks", h.cfg.AdminToken, `{"repo":"noslash","issue_number":1,"title":"t"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad repo: %d %s", rec.Code, rec.Body.String())
	}
	// Health/readiness.
	for _, path := range []string{"/healthz", "/readyz"} {
		rec = do(http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func (h *apiHarness) internalPost(t *testing.T, runID, path, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/runs/"+runID+"/"+path, bytes.NewReader(raw))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.internal.ServeHTTP(rec, req)
	return rec
}

func (h *apiHarness) mintToken(t *testing.T, runID, role string) string {
	t.Helper()
	tok, nonce, exp, err := h.tokens.Mint(runID, role, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	uid := uuid.MustParse(runID)
	if err := h.st.CreateRunToken(context.Background(), nonce, uid, exp); err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestInternalEndpointsCapabilityAndBudget(t *testing.T) {
	h := newAPIHarness(t)
	// Submit a task (run starts queued).
	task, run, err := h.engine.SubmitIssue(context.Background(), workflow.SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 9, IssueTitle: "Internal API test", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	runID := run.ID.String()

	modelBody := map[string]any{
		"role":     "architect",
		"messages": []map[string]string{{"role": "system", "content": "AEGIS_ROLE: architect\nYou are the architect."}, {"role": "user", "content": "plan it"}},
		"tools":    []map[string]any{},
	}

	// Missing token.
	rec := h.internalPost(t, runID, "model/complete", "", modelBody)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("missing token: %d, want 401", rec.Code)
	}
	// Forged token.
	rec = h.internalPost(t, runID, "model/complete", "afc1.eyJ9.AAAA", modelBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("forged token: %d, want 403", rec.Code)
	}
	// Token minted for another run.
	otherRun := uuid.NewString()
	otherToken, _, _, err := h.tokens.Mint(otherRun, "architect", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rec = h.internalPost(t, runID, "model/complete", otherToken, modelBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("token for other run: %d, want 403", rec.Code)
	}
	// Token for the wrong role.
	archTok := h.mintToken(t, runID, "architect")
	devTok := h.mintToken(t, runID, "developer")
	rec = h.internalPost(t, runID, "model/complete", devTok, modelBody)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "different role") {
		t.Errorf("role mismatch: %d %s", rec.Code, rec.Body.String())
	}

	// Run is still queued: the gateway must refuse model calls for non-running runs.
	rec = h.internalPost(t, runID, "model/complete", archTok, modelBody)
	if rec.Code == http.StatusOK {
		t.Fatalf("model call succeeded for a queued run: %s", rec.Body.String())
	}

	// Start the run; the same token now works and the fake provider returns a submit_result call.
	if err := h.st.MarkRunStarted(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	rec = h.internalPost(t, runID, "model/complete", archTok, modelBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("model complete: %d %s", rec.Code, rec.Body.String())
	}
	var completion modelgateway.CompletionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &completion); err != nil {
		t.Fatal(err)
	}
	if len(completion.Message.ToolCalls) != 1 || completion.Message.ToolCalls[0].Name != "submit_result" {
		t.Errorf("unexpected completion: %+v", completion)
	}
	var calls int
	var spent float64
	if err := h.pool.QueryRow(context.Background(), `SELECT model_calls, spent_usd::float8 FROM runs WHERE id=$1`, run.ID).Scan(&calls, &spent); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("model_calls = %d, want 1 (the queued-run attempt must not have been authorized)", calls)
	}
	var callRows int
	_ = h.pool.QueryRow(context.Background(), `SELECT count(*) FROM model_calls WHERE run_id=$1`, run.ID).Scan(&callRows)
	if callRows != 1 {
		t.Errorf("model_calls rows = %d, want 1", callRows)
	}

	// Revoked token is rejected.
	if err := h.st.RevokeRunTokens(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	rec = h.internalPost(t, runID, "model/complete", archTok, modelBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("revoked token: %d, want 403", rec.Code)
	}

	// Budget exhaustion: set the run budget to zero and try again with a fresh token.
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET budget_usd=0 WHERE id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	fresh := h.mintToken(t, runID, "architect")
	rec = h.internalPost(t, runID, "model/complete", fresh, modelBody)
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "budget_exhausted") {
		t.Errorf("budget exhaustion: %d %s, want 402 budget_exhausted", rec.Code, rec.Body.String())
	}

	// Model call cap: set budget back and max_model_calls to the current count.
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET budget_usd=10, max_model_calls=model_calls WHERE id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	fresh2 := h.mintToken(t, runID, "architect")
	rec = h.internalPost(t, runID, "model/complete", fresh2, modelBody)
	if rec.Code != http.StatusPaymentRequired {
		t.Errorf("call cap: %d %s, want 402", rec.Code, rec.Body.String())
	}

	// ---- tools/execute ----
	// No sandbox attached yet → retryable 503.
	toolBody := map[string]any{"role": "developer", "tool": "read_file", "arguments": map[string]any{"path": "calc/calc.go"}}
	toolsTok := h.mintToken(t, runID, "developer")
	rec = h.internalPost(t, runID, "tools/execute", toolsTok, toolBody)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "sandbox_unavailable") {
		t.Errorf("tools without sandbox: %d %s", rec.Code, rec.Body.String())
	}
	// Attach a sandbox and seed the base files.
	sbxID, _ := h.sbx.Create(context.Background(), sandbox.Spec{ID: runID})
	_ = h.sbx.Seed(context.Background(), sbxID, map[string][]byte{"calc/calc.go": []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"), "aegisforge.yaml": []byte("version: 1\n")})
	if err := h.st.SetRunSandbox(context.Background(), run.ID, sbxID); err != nil {
		t.Fatal(err)
	}
	// Role mismatch rejected.
	rec = h.internalPost(t, runID, "tools/execute", fresh2, toolBody)
	if rec.Code != http.StatusForbidden {
		t.Errorf("tools role mismatch: %d %s", rec.Code, rec.Body.String())
	}
	// Allowed read.
	rec = h.internalPost(t, runID, "tools/execute", toolsTok, toolBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "func Add") {
		t.Errorf("tools read: %d %s", rec.Code, rec.Body.String())
	}
	// Protected write → HTTP 200, ok=false, protected_path.
	rec = h.internalPost(t, runID, "tools/execute", toolsTok, map[string]any{"role": "developer", "tool": "write_file", "arguments": map[string]any{"path": ".github/workflows/ci.yml", "content": "evil"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":false`) || !strings.Contains(rec.Body.String(), "protected_path") {
		t.Errorf("protected write: %d %s", rec.Code, rec.Body.String())
	}
	// Disallowed command.
	rec = h.internalPost(t, runID, "tools/execute", toolsTok, map[string]any{"role": "developer", "tool": "run_command", "arguments": map[string]any{"argv": []string{"bash", "-c", "id"}}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "command_not_allowed") {
		t.Errorf("disallowed command: %d %s", rec.Code, rec.Body.String())
	}
	// Tool invocations were audited.
	var toolRows int
	_ = h.pool.QueryRow(context.Background(), `SELECT count(*) FROM tool_invocations WHERE run_id=$1`, run.ID).Scan(&toolRows)
	if toolRows != 3 {
		t.Errorf("tool_invocations rows = %d, want 3", toolRows)
	}
	_ = task
}
