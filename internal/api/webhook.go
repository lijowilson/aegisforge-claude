package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/workflow"
)

type webhookPayload struct {
	Action string `json:"action"`
	Issue  *struct {
		Number      int    `json:"number"`
		Title       string `json:"title"`
		Body        string `json:"body"`
		HTMLURL     string `json:"html_url"`
		PullRequest *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	} `json:"issue"`
	Label *struct {
		Name string `json:"name"`
	} `json:"label"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"sender"`
}

// handleGitHubWebhook verifies the HMAC signature, filters untrusted input
// (allowlisted repo, trigger label, non-bot actor with write permission, rate
// limits) and enqueues a run.
func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	s.metrics.WebhooksReceived.Add(1)
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read body"})
		return
	}
	if s.cfg.WebhookSecret == "" {
		s.metrics.WebhooksRejected.Add(1)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "webhook secret is not configured"})
		return
	}
	if !github.VerifyWebhookSignature(s.cfg.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		s.metrics.WebhooksRejected.Add(1)
		s.engine.Audit().Record(r.Context(), nil, nil, "github:unknown", "webhook.signature_invalid", map[string]any{
			"event": r.Header.Get("X-GitHub-Event"),
		})
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid signature"})
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	if delivery := r.Header.Get("X-GitHub-Delivery"); delivery != "" {
		fresh, derr := s.store.RecordDelivery(r.Context(), delivery, event)
		if derr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delivery dedupe failed"})
			return
		}
		if !fresh {
			writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
			return
		}
	}
	if event != "issues" {
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "unsupported event"})
		return
	}
	var p webhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid payload"})
		return
	}
	ignored := func(reason string, auditAction string) {
		s.engine.Audit().Record(r.Context(), nil, nil, "github:"+p.Sender.Login, auditAction, map[string]any{
			"reason": reason, "repo": p.Repository.FullName, "action": p.Action,
		})
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": reason})
	}
	if p.Issue == nil || p.Action != "opened" && p.Action != "labeled" {
		ignored("unsupported action", "webhook.ignored")
		return
	}
	if p.Issue.PullRequest != nil {
		ignored("issue payload is a pull request", "webhook.ignored")
		return
	}
	if p.Sender.Type == "Bot" || strings.HasSuffix(p.Sender.Login, "[bot]") {
		ignored("bot actors cannot trigger runs", "webhook.actor_rejected")
		return
	}

	repo, err := s.store.GetRepo(r.Context(), p.Repository.FullName)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "repository lookup failed"})
		return
	}
	if repo == nil || !repo.Enabled {
		ignored("repository is not allowlisted", "webhook.repo_ignored")
		return
	}

	// Trigger label: must be present when the issue is opened, or be the label
	// that was just added.
	trigger := repo.TriggerLabel
	hasTrigger := false
	if p.Action == "labeled" {
		hasTrigger = p.Label != nil && p.Label.Name == trigger
	} else {
		for _, l := range p.Issue.Labels {
			if l.Name == trigger {
				hasTrigger = true
				break
			}
		}
	}
	if !hasTrigger {
		ignored("trigger label not present", "webhook.label_ignored")
		return
	}

	// Only humans with sufficient repository permission may trigger work.
	owner, name, _ := strings.Cut(p.Repository.FullName, "/")
	perm, err := s.gh.GetPermission(r.Context(), owner, name, p.Sender.Login)
	if err != nil {
		s.log.Warn("permission lookup failed", "actor", p.Sender.Login, "repo", p.Repository.FullName, "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "permission lookup failed"})
		return
	}
	if config.PermissionRank(perm) < config.PermissionRank(s.cfg.MinTriggerPermission) {
		s.metrics.WebhooksRejected.Add(1)
		s.engine.Audit().Record(r.Context(), nil, nil, "github:"+p.Sender.Login, "webhook.actor_rejected", map[string]any{
			"repo": p.Repository.FullName, "issue": p.Issue.Number, "permission": perm, "required": s.cfg.MinTriggerPermission,
		})
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "actor lacks permission to trigger AegisForge"})
		return
	}

	baseRef := p.Repository.DefaultBranch
	if baseRef == "" {
		baseRef = repo.DefaultBranch
	}
	task, run, err := s.engine.SubmitIssue(r.Context(), workflow.SubmitIssueInput{
		RepoFullName: p.Repository.FullName, IssueNumber: p.Issue.Number, IssueTitle: p.Issue.Title,
		IssueBody: p.Issue.Body, IssueURL: p.Issue.HTMLURL, RequestedBy: p.Sender.Login,
		Source: "github", BaseRef: baseRef,
	})
	if err != nil {
		switch {
		case errors.Is(err, workflow.ErrActiveTaskExists):
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "ignored", "reason": "active task already exists"})
		case errors.Is(err, workflow.ErrActorRateLimited), errors.Is(err, workflow.ErrRepoBusy):
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		case errors.Is(err, workflow.ErrRepoNotAllowed), errors.Is(err, workflow.ErrManifestInvalid):
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		default:
			s.log.Error("webhook submit failed", "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to enqueue task"})
		}
		return
	}
	s.engine.CommentOnIssue(r.Context(), task, fmt.Sprintf(
		"AegisForge accepted this issue and queued run `%s`.\n\nA scoped pull request will be opened for human review if planning, coding, QA and the automated policy gate all pass. AegisForge never merges pull requests or deploys anything.",
		run.ID))
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status": "queued", "task_id": task.ID, "run_id": run.ID, "base_sha": task.BaseSHA,
	})
}
