package store

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// RunWithTask is a run joined with the task fields the admin console shows.
type RunWithTask struct {
	Run          Run
	RepoFullName string
	IssueNumber  int
	IssueTitle   string
	IssueURL     string
	RequestedBy  string
	BaseRef      string
	TaskStatus   string
	PRNumber     *int
	PRURL        *string
	HeadSHA      *string
}

// ListRunsWithTask lists runs newest first. activeOnly limits to queued/running.
func (s *Store) ListRunsWithTask(ctx context.Context, activeOnly bool, limit int) ([]RunWithTask, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT r.id, r.task_id, r.attempt, r.status, r.step, r.base_sha, r.manifest, r.sandbox_id, r.branch_name,
		       r.budget_usd::float8, r.spent_usd::float8, r.max_model_calls, r.model_calls, r.prompt_tokens, r.completion_tokens,
		       r.qa_iterations, r.error_code, r.error_message, r.started_at, r.finished_at, r.created_at,
		       t.repo_full_name, t.issue_number, t.issue_title, t.issue_url, t.requested_by, t.base_ref, t.status,
		       t.pr_number, t.pr_url, t.head_sha
		FROM runs r JOIN tasks t ON t.id=r.task_id
		WHERE (NOT $1 OR r.status IN ('queued','running'))
		ORDER BY r.created_at DESC
		LIMIT $2`, activeOnly, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunWithTask{}
	for rows.Next() {
		var rt RunWithTask
		r := &rt.Run
		if err := rows.Scan(&r.ID, &r.TaskID, &r.Attempt, &r.Status, &r.Step, &r.BaseSHA, &r.Manifest, &r.SandboxID, &r.BranchName,
			&r.BudgetUSD, &r.SpentUSD, &r.MaxModelCalls, &r.ModelCalls, &r.PromptTokens, &r.CompletionTokens,
			&r.QAIterations, &r.ErrorCode, &r.ErrorMessage, &r.StartedAt, &r.FinishedAt, &r.CreatedAt,
			&rt.RepoFullName, &rt.IssueNumber, &rt.IssueTitle, &rt.IssueURL, &rt.RequestedBy, &rt.BaseRef, &rt.TaskStatus,
			&rt.PRNumber, &rt.PRURL, &rt.HeadSHA); err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

// StatusCount is one task-status bucket.
type StatusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// TaskStatusCounts returns the number of tasks per status across all time.
func (s *Store) TaskStatusCounts(ctx context.Context) ([]StatusCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT status, count(*) FROM tasks GROUP BY status ORDER BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StatusCount{}
	for rows.Next() {
		var sc StatusCount
		if err := rows.Scan(&sc.Status, &sc.Count); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// DailyStat is one day of activity for the dashboard trend chart.
type DailyStat struct {
	Day           string  `json:"day"` // YYYY-MM-DD (database timezone)
	RunsStarted   int     `json:"runs_started"`
	RunsSucceeded int     `json:"runs_succeeded"`
	RunsFailed    int     `json:"runs_failed"`
	ModelCalls    int     `json:"model_calls"`
	ToolCalls     int     `json:"tool_calls"`
	SpendUSD      float64 `json:"spend_usd"`
}

// DailyStats returns per-day buckets for the last `days` days (only days with
// activity; the caller fills gaps).
func (s *Store) DailyStats(ctx context.Context, days int) ([]DailyStat, error) {
	if days <= 0 || days > 90 {
		days = 14
	}
	byDay := map[string]*DailyStat{}
	get := func(day time.Time) *DailyStat {
		key := day.Format("2006-01-02")
		if d, ok := byDay[key]; ok {
			return d
		}
		d := &DailyStat{Day: key}
		byDay[key] = d
		return d
	}
	// Runs started per day.
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(started_at, created_at)::date, count(*)
		FROM runs
		WHERE COALESCE(started_at, created_at) >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY 1`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day time.Time
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			rows.Close()
			return nil, err
		}
		get(day).RunsStarted = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Runs finished per day.
	rows, err = s.pool.Query(ctx, `
		SELECT finished_at::date,
		       count(*) FILTER (WHERE status='succeeded'),
		       count(*) FILTER (WHERE status='failed')
		FROM runs
		WHERE finished_at IS NOT NULL AND finished_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY 1`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day time.Time
		var okN, failN int
		if err := rows.Scan(&day, &okN, &failN); err != nil {
			rows.Close()
			return nil, err
		}
		d := get(day)
		d.RunsSucceeded, d.RunsFailed = okN, failN
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Model calls and spend per day.
	rows, err = s.pool.Query(ctx, `
		SELECT created_at::date, count(*), COALESCE(sum(cost_usd), 0)::float8
		FROM model_calls
		WHERE created_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY 1`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day time.Time
		var n int
		var spend float64
		if err := rows.Scan(&day, &n, &spend); err != nil {
			rows.Close()
			return nil, err
		}
		d := get(day)
		d.ModelCalls, d.SpendUSD = n, spend
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Tool calls per day.
	rows, err = s.pool.Query(ctx, `
		SELECT created_at::date, count(*)
		FROM tool_invocations
		WHERE created_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY 1`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var day time.Time
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			rows.Close()
			return nil, err
		}
		get(day).ToolCalls = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]DailyStat, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	sortDaily(out)
	return out, nil
}

func sortDaily(out []DailyStat) {
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Day < out[j-1].Day; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
}

// TodayStats summarises the current database day.
type TodayStats struct {
	Day           string
	RunsStarted   int
	RunsSucceeded int
	RunsFailed    int
	ModelCalls    int
	ToolCalls     int
	SpendUSD      float64
}

// RunStatusCount is one run-status bucket.
type RunStatusCount struct {
	Status string `json:"status"`
	Count  int    `json:"count"`
}

// RunStatusCounts returns the number of runs per status across all time.
func (s *Store) RunStatusCounts(ctx context.Context) ([]RunStatusCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT status, count(*) FROM runs GROUP BY status ORDER BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunStatusCount{}
	for rows.Next() {
		var rc RunStatusCount
		if err := rows.Scan(&rc.Status, &rc.Count); err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// TodayStats aggregates today's runs, calls, tools and spend.
func (s *Store) TodayStats(ctx context.Context) (TodayStats, error) {
	var t TodayStats
	err := s.pool.QueryRow(ctx, `
		SELECT
			(SELECT count(*) FROM runs WHERE COALESCE(started_at, created_at) >= date_trunc('day', now())),
			(SELECT count(*) FROM runs WHERE status='succeeded' AND finished_at >= date_trunc('day', now())),
			(SELECT count(*) FROM runs WHERE status='failed' AND finished_at >= date_trunc('day', now())),
			(SELECT count(*) FROM model_calls WHERE created_at >= date_trunc('day', now())),
			(SELECT count(*) FROM tool_invocations WHERE created_at >= date_trunc('day', now())),
			(SELECT COALESCE(sum(cost_usd), 0)::float8 FROM model_calls WHERE created_at >= date_trunc('day', now()))`).
		Scan(&t.RunsStarted, &t.RunsSucceeded, &t.RunsFailed, &t.ModelCalls, &t.ToolCalls, &t.SpendUSD)
	if err != nil {
		return t, err
	}
	err = s.pool.QueryRow(ctx, `SELECT to_char(now(), 'YYYY-MM-DD')`).Scan(&t.Day)
	return t, err
}

// RoleStats is per-agent-role activity for a time window or a single run.
type RoleStats struct {
	Role             string  `json:"role"`
	ModelCalls       int64   `json:"model_calls"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
	AvgDurationMS    float64 `json:"avg_duration_ms"`
	ToolCalls        int64   `json:"tool_calls"`
	ToolDenials      int64   `json:"tool_denials"`
}

// RoleStats returns model and tool activity per role for the last `days` days.
func (s *Store) RoleStats(ctx context.Context, days int) ([]RoleStats, error) {
	if days <= 0 || days > 90 {
		days = 14
	}
	byRole := map[string]*RoleStats{}
	get := func(role string) *RoleStats {
		if r, ok := byRole[role]; ok {
			return r
		}
		r := &RoleStats{Role: role}
		byRole[role] = r
		return r
	}
	rows, err := s.pool.Query(ctx, `
		SELECT role, count(*), COALESCE(sum(prompt_tokens),0), COALESCE(sum(completion_tokens),0),
		       COALESCE(sum(cost_usd),0)::float8, COALESCE(avg(duration_ms),0)::float8
		FROM model_calls
		WHERE created_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY role`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r RoleStats
		if err := rows.Scan(&r.Role, &r.ModelCalls, &r.PromptTokens, &r.CompletionTokens, &r.CostUSD, &r.AvgDurationMS); err != nil {
			rows.Close()
			return nil, err
		}
		*get(r.Role) = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `
		SELECT role, count(*), count(*) FILTER (WHERE NOT ok)
		FROM tool_invocations
		WHERE created_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY role`, days)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var role string
		var calls, denials int64
		if err := rows.Scan(&role, &calls, &denials); err != nil {
			rows.Close()
			return nil, err
		}
		r := get(role)
		r.ToolCalls, r.ToolDenials = calls, denials
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]RoleStats, 0, len(byRole))
	for _, role := range []string{"architect", "developer", "qa"} {
		if r, ok := byRole[role]; ok {
			out = append(out, *r)
			delete(byRole, role)
		} else {
			out = append(out, RoleStats{Role: role})
		}
	}
	for _, r := range byRole {
		out = append(out, *r)
	}
	return out, nil
}

// ToolStat is usage of one tool across a time window.
type ToolStat struct {
	Tool   string `json:"tool"`
	Calls  int64  `json:"calls"`
	Denied int64  `json:"denied"`
}

// ToolStats returns tool usage for the last `days` days.
func (s *Store) ToolStats(ctx context.Context, days int) ([]ToolStat, error) {
	if days <= 0 || days > 90 {
		days = 14
	}
	rows, err := s.pool.Query(ctx, `
		SELECT tool, count(*), count(*) FILTER (WHERE NOT ok)
		FROM tool_invocations
		WHERE created_at >= date_trunc('day', now()) - make_interval(days => $1::int - 1)
		GROUP BY tool ORDER BY count(*) DESC, tool LIMIT 16`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolStat{}
	for rows.Next() {
		var t ToolStat
		if err := rows.Scan(&t.Tool, &t.Calls, &t.Denied); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ModelCallsByRole returns per-role model activity for one run.
func (s *Store) ModelCallsByRole(ctx context.Context, runID uuid.UUID) ([]RoleStats, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT role, count(*), COALESCE(sum(prompt_tokens),0), COALESCE(sum(completion_tokens),0),
		       COALESCE(sum(cost_usd),0)::float8, COALESCE(avg(duration_ms),0)::float8
		FROM model_calls WHERE run_id=$1 GROUP BY role`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRole := map[string]*RoleStats{}
	for rows.Next() {
		var r RoleStats
		if err := rows.Scan(&r.Role, &r.ModelCalls, &r.PromptTokens, &r.CompletionTokens, &r.CostUSD, &r.AvgDurationMS); err != nil {
			return nil, err
		}
		byRole[r.Role] = &r
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	trows, err := s.pool.Query(ctx, `SELECT role, count(*), count(*) FILTER (WHERE NOT ok) FROM tool_invocations WHERE run_id=$1 GROUP BY role`, runID)
	if err != nil {
		return nil, err
	}
	defer trows.Close()
	for trows.Next() {
		var role string
		var calls, denials int64
		if err := trows.Scan(&role, &calls, &denials); err != nil {
			return nil, err
		}
		if r, ok := byRole[role]; ok {
			r.ToolCalls, r.ToolDenials = calls, denials
		} else {
			byRole[role] = &RoleStats{Role: role, ToolCalls: calls, ToolDenials: denials}
		}
	}
	if err := trows.Err(); err != nil {
		return nil, err
	}
	out := make([]RoleStats, 0, len(byRole))
	for _, role := range []string{"architect", "developer", "qa"} {
		if r, ok := byRole[role]; ok {
			out = append(out, *r)
			delete(byRole, role)
		}
	}
	for _, r := range byRole {
		out = append(out, *r)
	}
	return out, nil
}

// ToolInvocationRow is one recorded tool call shown in the run detail view.
type ToolInvocationRow struct {
	ID          int64     `json:"id"`
	Role        string    `json:"role"`
	Tool        string    `json:"tool"`
	Arguments   []byte    `json:"arguments"`
	OK          bool      `json:"ok"`
	ErrorCode   string    `json:"error_code"`
	ExitCode    *int      `json:"exit_code,omitempty"`
	DurationMS  int       `json:"duration_ms"`
	OutputBytes int       `json:"output_bytes"`
	CreatedAt   time.Time `json:"created_at"`
}

// ListToolInvocations returns the most recent tool calls for a run.
func (s *Store) ListToolInvocations(ctx context.Context, runID uuid.UUID, limit int) ([]ToolInvocationRow, error) {
	if limit <= 0 || limit > 500 {
		limit = 80
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, role, tool, arguments, ok, error_code, exit_code, duration_ms, output_bytes, created_at
		FROM tool_invocations WHERE run_id=$1 ORDER BY id DESC LIMIT $2`, runID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ToolInvocationRow{}
	for rows.Next() {
		var r ToolInvocationRow
		if err := rows.Scan(&r.ID, &r.Role, &r.Tool, &r.Arguments, &r.OK, &r.ErrorCode, &r.ExitCode, &r.DurationMS, &r.OutputBytes, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
