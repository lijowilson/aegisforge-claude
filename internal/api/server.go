// Package api exposes the control plane's HTTP surfaces:
//
//   - Public router (AEGIS_LISTEN_ADDR): GitHub webhooks, health, metrics and
//     a read-only/admin API protected by a bearer token.
//   - Internal router (AEGIS_INTERNAL_LISTEN_ADDR): the model-complete and
//     tools-execute endpoints called by the Python agent runtime, protected by
//     per-run capability tokens.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/adminauth"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/settings"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
	"github.com/lijowilson/aegisforge-claude/internal/webui"
	"github.com/lijowilson/aegisforge-claude/internal/workflow"
)

// Server holds the API dependencies.
type Server struct {
	cfg      config.Config
	store    *store.Store
	engine   *workflow.Engine
	broker   *tools.Broker
	gateway  *modelgateway.Gateway
	gh       github.Client
	fakeGH   *github.FakeClient
	tokens   *policy.TokenManager
	metrics  *metrics.Metrics
	log      *slog.Logger
	auth     *adminauth.Authenticator
	settings *settings.Service
}

// NewServer constructs the API server.
func NewServer(
	cfg config.Config,
	st *store.Store,
	engine *workflow.Engine,
	broker *tools.Broker,
	gateway *modelgateway.Gateway,
	gh github.Client,
	fakeGH *github.FakeClient,
	tokens *policy.TokenManager,
	auth *adminauth.Authenticator,
	settingsSvc *settings.Service,
	m *metrics.Metrics,
	log *slog.Logger,
) *Server {
	return &Server{cfg: cfg, store: st, engine: engine, broker: broker, gateway: gateway, gh: gh, fakeGH: fakeGH, tokens: tokens, auth: auth, settings: settingsSvc, metrics: m, log: log}
}

// PublicHandler builds the public router: webhooks, health/metrics, admin
// authentication, the admin API (bearer token or session cookie + CSRF) and
// the embedded admin console SPA.
func (s *Server) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.Handle("GET /metrics", s.metrics.Handler())
	mux.HandleFunc("POST /webhooks/github", s.handleGitHubWebhook)

	// Admin console authentication.
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/v1/auth/session", s.handleSession)

	// Admin API.
	mux.HandleFunc("POST /api/v1/tasks", s.requireAdmin(s.handleCreateTask))
	mux.HandleFunc("GET /api/v1/tasks/{id}", s.requireAdmin(s.handleGetTask))
	mux.HandleFunc("GET /api/v1/runs", s.requireAdmin(s.handleListRuns))
	mux.HandleFunc("GET /api/v1/runs/{id}", s.requireAdmin(s.handleGetRun))
	mux.HandleFunc("GET /api/v1/runs/{id}/artifacts", s.requireAdmin(s.handleListArtifacts))
	mux.HandleFunc("GET /api/v1/runs/{id}/audit", s.requireAdmin(s.handleListAudit))
	mux.HandleFunc("GET /api/v1/pull-requests", s.requireAdmin(s.handleListPullRequests))
	mux.HandleFunc("GET /api/v1/runs/{id}/activity", s.requireAdmin(s.handleGetRunActivity))

	// Runtime configuration (admin console).
	mux.HandleFunc("GET /api/v1/repos", s.requireAdmin(s.handleListRepos))
	mux.HandleFunc("POST /api/v1/repos", s.requireAdmin(s.handleCreateRepo))
	mux.HandleFunc("PATCH /api/v1/repos/{id}", s.requireAdmin(s.handleUpdateRepo))
	mux.HandleFunc("DELETE /api/v1/repos/{id}", s.requireAdmin(s.handleDeleteRepo))
	mux.HandleFunc("GET /api/v1/settings/model", s.requireAdmin(s.handleGetModelSettings))
	mux.HandleFunc("PUT /api/v1/settings/model", s.requireAdmin(s.handlePutModelSettings))
	mux.HandleFunc("GET /api/v1/overview", s.requireAdmin(s.handleOverview))

	// Embedded admin console (single-page app) for every remaining GET route.
	mux.Handle("GET /", webui.Handler())
	return recoverMiddleware(s.log, securityHeaders(mux))
}

// InternalHandler builds the internal router used by the Python runtime.
func (s *Server) InternalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /internal/v1/runs/{runID}/model/complete", s.handleModelComplete)
	mux.HandleFunc("POST /internal/v1/runs/{runID}/tools/execute", s.handleToolExecute)
	mux.HandleFunc("GET /internal/v1/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return recoverMiddleware(s.log, mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "error": "database unreachable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

func recoverMiddleware(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Error("panic in http handler", "path", r.URL.Path, "panic", rec)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return errors.New("failed to read request body")
	}
	if int64(len(body)) > limit {
		return errors.New("request body too large")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

// ---- Admin: tasks / runs ------------------------------------------------

type createTaskRequest struct {
	Repo        string `json:"repo"`
	IssueNumber int    `json:"issue_number"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	RequestedBy string `json:"requested_by"`
	BaseRef     string `json:"base_ref"`
}

// handleCreateTask is the manual/admin entry point for submitting an issue.
// In real GitHub mode the issue is fetched from GitHub; in fake mode the title
// and body may be supplied inline.
func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	var in createTaskRequest
	if err := decodeJSONBody(w, r, 1<<20, &in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if in.Repo == "" || in.IssueNumber <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repo and issue_number are required"})
		return
	}
	actor := in.RequestedBy
	if actor == "" {
		actor = "admin"
	}
	title, body, issueURL := in.Title, in.Body, ""
	if strings.HasPrefix(in.Repo, "fixture/") {
		issueURL = fmt.Sprintf("https://github.example/%s/issues/%d", in.Repo, in.IssueNumber)
	} else if owner, _, ok := strings.Cut(in.Repo, "/"); ok && owner != "" {
		issueURL = fmt.Sprintf("https://github.com/%s/issues/%d", in.Repo, in.IssueNumber)
	}
	owner, name, ok := strings.Cut(in.Repo, "/")
	if !ok || owner == "" || name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "repo must be owner/name"})
		return
	}
	if title == "" {
		iss, err := s.gh.GetIssue(r.Context(), owner, name, in.IssueNumber)
		if err != nil {
			if errors.Is(err, github.ErrNotFound) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "issue not found"})
				return
			}
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "failed to fetch issue from GitHub"})
			return
		}
		title, body, issueURL = iss.Title, iss.Body, iss.URL
		if iss.IsPullRequest {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "pull requests are not accepted as issues"})
			return
		}
	}
	task, run, err := s.engine.SubmitIssue(r.Context(), workflow.SubmitIssueInput{
		RepoFullName: in.Repo, IssueNumber: in.IssueNumber, IssueTitle: title, IssueBody: body, IssueURL: issueURL,
		RequestedBy: actor, Source: "manual", BaseRef: in.BaseRef,
	})
	if err != nil {
		status, msg := workflowErrorStatus(err)
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"task_id": task.ID, "run_id": run.ID, "status": store.TaskQueued})
}

func workflowErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, workflow.ErrActiveTaskExists):
		return http.StatusConflict, err.Error()
	case errors.Is(err, workflow.ErrActorRateLimited), errors.Is(err, workflow.ErrRepoBusy):
		return http.StatusTooManyRequests, err.Error()
	case errors.Is(err, workflow.ErrRepoNotAllowed), errors.Is(err, workflow.ErrInvalidRepoName), errors.Is(err, workflow.ErrManifestInvalid):
		return http.StatusUnprocessableEntity, err.Error()
	default:
		return http.StatusInternalServerError, "failed to enqueue task"
	}
}

func (s *Server) handleGetTask(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task id"})
		return
	}
	task, err := s.store.GetTask(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load task"})
		return
	}
	writeJSON(w, http.StatusOK, taskDTO(task))
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	run, err := s.store.GetRun(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "run not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load run"})
		return
	}
	arts, _ := s.store.ListArtifacts(r.Context(), id)
	artifacts := make([]map[string]any, 0, len(arts))
	for _, a := range arts {
		entry := map[string]any{"kind": a.Kind, "iteration": a.Iteration, "created_at": a.CreatedAt}
		if a.Kind == store.ArtifactPlan || a.Kind == store.ArtifactQAReport || a.Kind == store.ArtifactDeveloperResult || a.Kind == store.ArtifactPR || a.Kind == store.ArtifactPolicyReport {
			var content any
			if json.Unmarshal(a.Content, &content) == nil {
				entry["content"] = content
			}
		}
		artifacts = append(artifacts, entry)
	}
	out := map[string]any{"run": runDTO(run), "artifacts": artifacts, "agent_activity": s.runActivityDTO(r, id)}
	if task, terr := s.store.GetTask(r.Context(), run.TaskID); terr == nil {
		out["task"] = taskDTO(task)
	}
	writeJSON(w, http.StatusOK, out)
}

// handleGetRunActivity returns the per-role model and tool activity for a run.
func (s *Server) handleGetRunActivity(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	if _, err := s.store.GetRun(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "run not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load run"})
		return
	}
	writeJSON(w, http.StatusOK, s.runActivityDTO(r, id))
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	arts, err := s.store.ListArtifacts(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list artifacts"})
		return
	}
	out := make([]map[string]any, 0, len(arts))
	for _, a := range arts {
		var content any
		_ = json.Unmarshal(a.Content, &content)
		out = append(out, map[string]any{"kind": a.Kind, "iteration": a.Iteration, "content": content, "created_at": a.CreatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"run_id": id, "artifacts": out})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid run id"})
		return
	}
	events, err := s.store.ListAudit(r.Context(), &id, nil, 500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list audit events"})
		return
	}
	out := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		var payload any
		_ = json.Unmarshal(ev.Payload, &payload)
		out = append(out, map[string]any{
			"id": ev.ID, "run_id": ev.RunID, "task_id": ev.TaskID, "actor": ev.Actor,
			"action": ev.Action, "payload": payload, "created_at": ev.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"run_id": id, "events": out})
}

func (s *Server) handleListPullRequests(w http.ResponseWriter, _ *http.Request) {
	if s.fakeGH == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pull-request listing is only available in fake GitHub mode"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pull_requests": s.fakeGH.PullRequests()})
}

func taskDTO(t *store.Task) map[string]any {
	return map[string]any{
		"id": t.ID, "repo": t.RepoFullName, "issue_number": t.IssueNumber, "issue_title": t.IssueTitle,
		"issue_url": t.IssueURL, "requested_by": t.RequestedBy, "source": t.Source, "base_ref": t.BaseRef,
		"base_sha": t.BaseSHA, "status": t.Status, "status_reason": t.StatusReason,
		"pr_number": t.PRNumber, "pr_url": t.PRURL, "head_sha": t.HeadSHA, "created_at": t.CreatedAt, "updated_at": t.UpdatedAt,
	}
}

func runDTO(r *store.Run) map[string]any {
	return map[string]any{
		"id": r.ID, "task_id": r.TaskID, "attempt": r.Attempt, "status": r.Status, "step": r.Step,
		"base_sha": r.BaseSHA, "sandbox_id": r.SandboxID, "branch_name": r.BranchName,
		"budget_usd": r.BudgetUSD, "spent_usd": r.SpentUSD, "max_model_calls": r.MaxModelCalls, "model_calls": r.ModelCalls,
		"prompt_tokens": r.PromptTokens, "completion_tokens": r.CompletionTokens, "qa_iterations": r.QAIterations,
		"error_code": r.ErrorCode, "error_message": r.ErrorMessage,
		"started_at": r.StartedAt, "finished_at": r.FinishedAt, "created_at": r.CreatedAt,
	}
}
