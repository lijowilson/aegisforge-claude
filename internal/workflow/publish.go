package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
)

const toolsSnapshotMax = tools.SnapshotMaxBytes

type planView struct {
	Summary            string   `json:"summary"`
	Approach           string   `json:"approach"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	PlannedFiles       []string `json:"planned_files"`
	TestPlan           []string `json:"test_plan"`
	Risk               string   `json:"risk"`
}

type qaView struct {
	Verdict  string   `json:"verdict"`
	Summary  string   `json:"summary"`
	Findings []string `json:"findings"`
	Checks   []struct {
		Name    string `json:"name"`
		Status  string `json:"status"`
		Details string `json:"details"`
	} `json:"checks"`
	TestsRun []struct {
		Argv     []string `json:"argv"`
		ExitCode int      `json:"exit_code"`
		Summary  string   `json:"summary"`
	} `json:"tests_run"`
}

func shortRunID(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// publish opens the scoped pull request on GitHub. It is the ONLY place in the
// control plane that talks to GitHub's write API, and it can only create a
// branch, a commit on top of the pinned base SHA, and a pull request. Merge
// and approval APIs are not part of the github.Client interface at all.
func (e *Engine) publish(ctx context.Context, rs *runState, planRaw, qaRaw json.RawMessage, report policy.PolicyReport, changes []policy.Change) (github.PRResult, error) {
	e.setStep(ctx, rs.run.ID, "publishing")
	if fresh, err := e.store.GetRun(ctx, rs.run.ID); err == nil {
		rs.run = fresh // refresh spend/token counters for the PR metadata
	}
	branch := fmt.Sprintf("aegisforge/issue-%d-%s", rs.task.IssueNumber, shortRunID(rs.run.ID))
	if rs.run.BranchName != nil && *rs.run.BranchName != "" {
		branch = *rs.run.BranchName
	}
	if err := e.store.SetRunBranch(ctx, rs.run.ID, branch); err != nil {
		return github.PRResult{}, transientErr("internal", "persist branch name", err)
	}

	files := make([]github.FileChange, 0, len(changes))
	for _, c := range changes {
		if c.Status == policy.StatusDeleted {
			files = append(files, github.FileChange{Path: c.Path, Delete: true})
		} else {
			files = append(files, github.FileChange{Path: c.Path, Content: c.Content})
		}
	}
	title := fmt.Sprintf("AegisForge: %s", truncateTitle(rs.task.IssueTitle, 72))
	body := buildPRBody(e, rs, planRaw, qaRaw, report, changes)
	commitMsg := fmt.Sprintf("AegisForge: implement issue #%d\n\nAutomated change for: %s\nRun: %s\n\nCo-Authored-By: AegisForge <aegisforge@users.noreply.github.com>",
		rs.task.IssueNumber, truncateTitle(rs.task.IssueTitle, 100), rs.run.ID)

	req := github.CreatePRRequest{
		Owner: rs.owner, Repo: rs.name, BaseSHA: rs.run.BaseSHA, BaseRef: rs.task.BaseRef,
		Branch: branch, CommitMessage: commitMsg, Title: title, Body: body,
		Files: files, Labels: []string{"aegisforge", "ai-generated", "needs-human-review"},
	}
	e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "system", "pr.creating", map[string]any{
		"branch": branch, "base_sha": rs.run.BaseSHA, "files": report.Files, "files_changed": report.FilesChanged, "lines_changed": report.LinesChanged,
	})
	res, err := e.gh.CreatePullRequest(ctx, req)
	if err != nil {
		var apiErr *github.APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 && apiErr.Status != 429 && apiErr.Status != 408 {
			return github.PRResult{}, terminalErr("publish_failed", fmt.Sprintf("GitHub rejected the pull request: %s", apiErr.Message), err)
		}
		return github.PRResult{}, transientErr("publish_unavailable", "GitHub publish failed", err)
	}
	prJSON, _ := json.Marshal(map[string]any{
		"number": res.Number, "url": res.URL, "head_sha": res.HeadSHA, "branch": res.Branch, "already_existed": res.AlreadyExisted,
	})
	if err := e.store.PutArtifact(ctx, store.Artifact{RunID: rs.run.ID, TaskID: rs.task.ID, Kind: store.ArtifactPR, Iteration: 0, Content: prJSON}); err != nil {
		return github.PRResult{}, transientErr("internal", "persist pr artifact", err)
	}
	if err := e.store.SetTaskPR(ctx, e.store.Pool(), rs.task.ID, res.Number, res.URL, res.HeadSHA); err != nil {
		return github.PRResult{}, transientErr("internal", "record pr on task", err)
	}
	e.audit.Record(ctx, &rs.run.ID, &rs.task.ID, "system", "pr.opened", map[string]any{
		"pr_number": res.Number, "pr_url": res.URL, "head_sha": res.HeadSHA, "branch": res.Branch,
	})
	e.commentOnIssue(ctx, rs.task, fmt.Sprintf("AegisForge opened pull request #%d for review: %s\n\nThis PR requires human review and merge. AegisForge does not merge pull requests, approve them, or deploy anything.", res.Number, res.URL))
	return res, nil
}

func truncateTitle(s string, max int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len([]rune(s)) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

func buildPRBody(e *Engine, rs *runState, planRaw, qaRaw json.RawMessage, report policy.PolicyReport, changes []policy.Change) string {
	var p planView
	_ = json.Unmarshal(planRaw, &p)
	var q qaView
	_ = json.Unmarshal(qaRaw, &q)

	var b strings.Builder
	fmt.Fprintf(&b, "## Summary\n\n%s\n\n", strings.TrimSpace(p.Summary))
	if rs.task.IssueURL != "" {
		fmt.Fprintf(&b, "Closes [#%d](%s)\n\n", rs.task.IssueNumber, rs.task.IssueURL)
	} else {
		fmt.Fprintf(&b, "Closes #%d\n\n", rs.task.IssueNumber)
	}

	b.WriteString("## Changes\n\n| File | Change | Lines (+/-) |\n|---|---|---|\n")
	for _, c := range changes {
		fmt.Fprintf(&b, "| `%s` | %s | +%d / -%d |\n", c.Path, c.Status, c.AddedLines, c.DeletedLines)
	}
	fmt.Fprintf(&b, "\n**Totals:** %d file(s), %d changed line(s). Risk assessed by the planning agent: **%s**.\n\n", report.FilesChanged, report.LinesChanged, p.Risk)

	b.WriteString("## Implementation plan\n\n")
	b.WriteString(policy.Truncate(strings.TrimSpace(p.Approach), 6000))
	b.WriteString("\n\n**Acceptance criteria**\n")
	for _, a := range p.AcceptanceCriteria {
		fmt.Fprintf(&b, "- %s\n", a)
	}
	b.WriteString("\n**Test plan**\n")
	for _, t := range p.TestPlan {
		fmt.Fprintf(&b, "- %s\n", t)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "## QA review\n\n**Verdict:** %s (iteration %d)\n\n%s\n\n", strings.ToUpper(q.Verdict), rs.run.QAIterations, strings.TrimSpace(q.Summary))
	if len(q.Checks) > 0 {
		for _, c := range q.Checks {
			fmt.Fprintf(&b, "- **%s** — %s: %s\n", c.Status, c.Name, policy.Truncate(c.Details, 400))
		}
		b.WriteString("\n")
	}
	if len(q.TestsRun) > 0 {
		b.WriteString("**Commands executed in the sandbox**\n\n")
		for _, t := range q.TestsRun {
			fmt.Fprintf(&b, "- `%s` → exit code %d", strings.Join(t.Argv, " "), t.ExitCode)
			if t.Summary != "" {
				fmt.Fprintf(&b, " — %s", policy.Truncate(t.Summary, 200))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	b.WriteString("## Automated policy gate\n\n")
	fmt.Fprintf(&b, "- **Passed:** protected paths untouched, only allowlisted paths changed, size limits respected (max %d files / %d lines / %d bytes per file)\n",
		rs.manifest.Limits.MaxFiles, rs.manifest.Limits.MaxChangedLines, rs.manifest.Limits.MaxFileBytes)
	fmt.Fprintf(&b, "- **Commands available in sandbox:** %s\n", formatArgvList(rs.manifest.Commands.Allow))
	b.WriteString("- **Sandbox:** no network, read-only root filesystem, non-root user, dropped capabilities, resource-limited, destroyed after the run\n\n")

	b.WriteString("## Run metadata\n\n")
	fmt.Fprintf(&b, "- Task: `%s`\n- Run: `%s`\n- Base commit: `%s`\n- Branch: `%s`\n", rs.task.ID, rs.run.ID, rs.run.BaseSHA, deref(rs.run.BranchName))
	fmt.Fprintf(&b, "- Model provider: `%s`\n- Model calls: %d of %d max\n- Tokens: %d prompt / %d completion\n- Spend: $%.4f of $%.2f run budget\n",
		e.cfg.ModelProvider, rs.run.ModelCalls, rs.run.MaxModelCalls, rs.run.PromptTokens, rs.run.CompletionTokens, rs.run.SpentUSD, rs.run.BudgetUSD)
	fmt.Fprintf(&b, "- Full audit trail: `GET /api/v1/runs/%s/audit`\n\n", rs.run.ID)

	b.WriteString("## Human oversight required\n\n")
	b.WriteString("This pull request was created by **AegisForge**, an autonomous coding assistant. It has **not** been reviewed, approved, merged, or deployed by a human. ")
	b.WriteString("Protected CI must pass on the exact head commit and a human must review and merge this PR. AegisForge has no merge, approval, production or deployment access.\n\n")
	b.WriteString("🤖 Generated with [AegisForge](https://github.com/lijowilson/aegisforge-claude)\n")
	return b.String()
}

func formatArgvList(list [][]string) string {
	if len(list) == 0 {
		return "_none (no commands allowed by manifest)_"
	}
	parts := make([]string, 0, len(list))
	for _, argv := range list {
		parts = append(parts, "`"+strings.Join(argv, " ")+"`")
	}
	return strings.Join(parts, ", ")
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
