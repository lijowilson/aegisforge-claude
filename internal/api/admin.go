package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/settings"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

var (
	repoNameRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	branchNameRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)
)

func validateTriggerLabel(label string) (string, bool) {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 50 {
		return "", false
	}
	for _, r := range label {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return label, true
}

func validateBranch(branch string) (string, bool) {
	b := strings.TrimSpace(branch)
	if !branchNameRe.MatchString(b) || strings.Contains(b, "..") || strings.HasPrefix(b, "/") || strings.HasSuffix(b, "/") || strings.HasPrefix(b, ".") {
		return "", false
	}
	return b, true
}

func repoDTO(r store.Repo) map[string]any {
	return map[string]any{
		"id": r.ID, "full_name": r.FullName, "enabled": r.Enabled, "trigger_label": r.TriggerLabel,
		"default_branch": r.DefaultBranch, "created_at": r.CreatedAt, "updated_at": r.UpdatedAt,
	}
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.store.ListRepos(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list repositories"})
		return
	}
	out := make([]map[string]any, 0, len(repos))
	for _, repo := range repos {
		out = append(out, repoDTO(repo))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repos": out, "github_mode": s.cfg.GitHubMode,
		"default_trigger_label": s.cfg.TriggerLabelDefault,
	})
}

func (s *Server) handleCreateRepo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		FullName      string  `json:"full_name"`
		TriggerLabel  *string `json:"trigger_label"`
		DefaultBranch string  `json:"default_branch"`
	}
	if err := decodeJSONBody(w, r, 8192, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	full := strings.TrimSpace(body.FullName)
	if len(full) > 140 || !repoNameRe.MatchString(full) || strings.Contains(full, "..") {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "repository must be in owner/name form"})
		return
	}
	label := s.cfg.TriggerLabelDefault
	if body.TriggerLabel != nil {
		label = *body.TriggerLabel
	}
	label, ok := validateTriggerLabel(label)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "trigger_label must be 1-50 printable characters"})
		return
	}
	branch := strings.TrimSpace(body.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	branch, ok = validateBranch(branch)
	if !ok {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "default_branch is not a valid branch name"})
		return
	}
	repo, err := s.store.CreateRepo(r.Context(), full, label, branch)
	if err != nil {
		if errors.Is(err, store.ErrRepoExists) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "repository already exists in the allowlist"})
			return
		}
		s.log.Error("create repo failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to add repository"})
		return
	}
	s.engine.Audit().Record(r.Context(), nil, nil, actorFrom(r), "repo.added", map[string]any{
		"repo": repo.FullName, "trigger_label": repo.TriggerLabel, "default_branch": repo.DefaultBranch,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"repo": repoDTO(repo)})
}

func (s *Server) handleUpdateRepo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repository id"})
		return
	}
	var body struct {
		Enabled       *bool   `json:"enabled"`
		TriggerLabel  *string `json:"trigger_label"`
		DefaultBranch *string `json:"default_branch"`
	}
	if err := decodeJSONBody(w, r, 8192, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	repo, err := s.store.GetRepoByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load repository"})
		return
	}
	enabled := repo.Enabled
	label := repo.TriggerLabel
	branch := repo.DefaultBranch
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	if body.TriggerLabel != nil {
		var ok bool
		label, ok = validateTriggerLabel(*body.TriggerLabel)
		if !ok {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "trigger_label must be 1-50 printable characters"})
			return
		}
	}
	if body.DefaultBranch != nil {
		var ok bool
		branch, ok = validateBranch(*body.DefaultBranch)
		if !ok {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "default_branch is not a valid branch name"})
			return
		}
	}
	updated, err := s.store.UpdateRepo(r.Context(), id, enabled, label, branch)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update repository"})
		return
	}
	s.engine.Audit().Record(r.Context(), nil, nil, actorFrom(r), "repo.updated", map[string]any{
		"repo": updated.FullName, "enabled": updated.Enabled, "trigger_label": updated.TriggerLabel, "default_branch": updated.DefaultBranch,
	})
	writeJSON(w, http.StatusOK, map[string]any{"repo": repoDTO(updated)})
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repository id"})
		return
	}
	repo, _ := s.store.GetRepoByID(r.Context(), id)
	err = s.store.DeleteRepo(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrRepoInUse):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "repository has existing tasks; disable it instead of deleting"})
		case errors.Is(err, store.ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "repository not found"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete repository"})
		}
		return
	}
	name := "unknown"
	if repo != nil {
		name = repo.FullName
	}
	s.engine.Audit().Record(r.Context(), nil, nil, actorFrom(r), "repo.removed", map[string]any{"repo": name, "id": id})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (s *Server) handleGetModelSettings(w http.ResponseWriter, r *http.Request) {
	view, err := s.settings.GetModel(r.Context())
	if err != nil {
		s.log.Error("load model settings failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load model settings"})
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type updateModelBody struct {
	Provider string            `json:"provider"`
	BaseURL  string            `json:"base_url"`
	Models   map[string]string `json:"models"`
	APIKey   string            `json:"api_key"`
}

func (s *Server) handlePutModelSettings(w http.ResponseWriter, r *http.Request) {
	var body updateModelBody
	if err := decodeJSONBody(w, r, 64<<10, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	view, err := s.settings.UpdateModel(r.Context(), actorFrom(r), settings.UpdateModelInput{
		Provider: body.Provider, BaseURL: body.BaseURL, Models: body.Models, APIKey: body.APIKey,
	})
	if err != nil {
		var ve *settings.ValidationError
		if errors.As(err, &ve) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": ve.Msg})
			return
		}
		s.log.Error("update model settings failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save model settings"})
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	active := r.URL.Query().Get("active") == "true" || r.URL.Query().Get("active") == "1"
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.store.ListRunsWithTask(r.Context(), active, limit)
	if err != nil {
		s.log.Error("list runs failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list runs"})
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, rt := range rows {
		out = append(out, runListDTO(rt))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out, "active_only": active})
}

func runListDTO(rt store.RunWithTask) map[string]any {
	r := rt.Run
	return map[string]any{
		"id": r.ID, "task_id": r.TaskID, "status": r.Status, "step": r.Step, "attempt": r.Attempt,
		"repo": rt.RepoFullName, "issue_number": rt.IssueNumber, "issue_title": rt.IssueTitle, "issue_url": rt.IssueURL,
		"requested_by": rt.RequestedBy, "base_ref": rt.BaseRef, "task_status": rt.TaskStatus,
		"spend_usd": r.SpentUSD, "budget_usd": r.BudgetUSD, "model_calls": r.ModelCalls, "max_model_calls": r.MaxModelCalls,
		"prompt_tokens": r.PromptTokens, "completion_tokens": r.CompletionTokens, "qa_iterations": r.QAIterations,
		"branch_name": r.BranchName, "pr_number": rt.PRNumber, "pr_url": rt.PRURL, "head_sha": rt.HeadSHA,
		"error_code": r.ErrorCode, "error_message": r.ErrorMessage,
		"started_at": r.StartedAt, "finished_at": r.FinishedAt, "created_at": r.CreatedAt,
	}
}

func fillDaily(rows []store.DailyStat, today string, days int) []store.DailyStat {
	byDay := make(map[string]store.DailyStat, len(rows))
	for _, r := range rows {
		byDay[r.Day] = r
	}
	end, err := time.Parse("2006-01-02", today)
	if err != nil {
		return rows
	}
	out := make([]store.DailyStat, 0, days)
	for i := days - 1; i >= 0; i-- {
		key := end.AddDate(0, 0, -i).Format("2006-01-02")
		if d, ok := byDay[key]; ok {
			d.Day = key
			out = append(out, d)
		} else {
			out = append(out, store.DailyStat{Day: key})
		}
	}
	return out
}

// handleOverview powers the admin dashboard: live counts, today's budget
// usage, 14-day trends, per-role agent activity, tool usage and live runs.
func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	active, err := s.store.ListRunsWithTask(ctx, true, 20)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load active runs"})
		return
	}
	recent, err := s.store.ListRunsWithTask(ctx, false, 10)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load recent runs"})
		return
	}
	taskStatuses, err := s.store.TaskStatusCounts(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load task counts"})
		return
	}
	runStatuses, err := s.store.RunStatusCounts(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load run counts"})
		return
	}
	today, err := s.store.TodayStats(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load today's stats"})
		return
	}
	daily, err := s.store.DailyStats(ctx, 14)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load daily stats"})
		return
	}
	roles, err := s.store.RoleStats(ctx, 14)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load role stats"})
		return
	}
	toolsStat, err := s.store.ToolStats(ctx, 14)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load tool stats"})
		return
	}

	activeOut := make([]map[string]any, 0, len(active))
	for _, rt := range active {
		activeOut = append(activeOut, runListDTO(rt))
	}
	recentOut := make([]map[string]any, 0, len(recent))
	for _, rt := range recent {
		recentOut = append(recentOut, runListDTO(rt))
	}
	remaining := s.cfg.DailyBudgetUSD - today.SpendUSD
	if remaining < 0 {
		remaining = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"generated_at":   time.Now().UTC(),
		"github_mode":    s.cfg.GitHubMode,
		"model_provider": s.gateway.ProviderName(),
		"counts": map[string]any{
			"tasks_by_status": taskStatuses,
			"runs_by_status":  runStatuses,
		},
		"today": map[string]any{
			"day": today.Day, "runs_started": today.RunsStarted, "runs_succeeded": today.RunsSucceeded,
			"runs_failed": today.RunsFailed, "model_calls": today.ModelCalls, "tool_calls": today.ToolCalls,
			"spend_usd": today.SpendUSD, "daily_budget_usd": s.cfg.DailyBudgetUSD, "budget_remaining_usd": remaining,
		},
		"active_runs": activeOut,
		"recent_runs": recentOut,
		"daily":       fillDaily(daily, today.Day, 14),
		"roles":       roles,
		"tools":       toolsStat,
	})
}

// runActivityDTO builds the agent-activity section of the run detail response.
func (s *Server) runActivityDTO(r *http.Request, runID uuid.UUID) map[string]any {
	roleStats, err := s.store.ModelCallsByRole(r.Context(), runID)
	if err != nil {
		roleStats = []store.RoleStats{}
	}
	rows, err := s.store.ListToolInvocations(r.Context(), runID, 80)
	if err != nil {
		rows = []store.ToolInvocationRow{}
	}
	toolsOut := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var args any
		if json.Unmarshal(row.Arguments, &args) != nil {
			args = string(row.Arguments)
		}
		toolsOut = append(toolsOut, map[string]any{
			"id": row.ID, "role": row.Role, "tool": row.Tool, "arguments": args, "ok": row.OK,
			"error_code": row.ErrorCode, "exit_code": row.ExitCode, "duration_ms": row.DurationMS,
			"output_bytes": row.OutputBytes, "created_at": row.CreatedAt,
		})
	}
	return map[string]any{"model_calls_by_role": roleStats, "recent_tools": toolsOut}
}
