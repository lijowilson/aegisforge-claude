package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/adminauth"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/workflow"
)

type reqAuth struct {
	bearer string
	cookie *http.Cookie
	csrf   string
}

func (h *apiHarness) doJSON(t *testing.T, method, path, body string, a reqAuth) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+a.bearer)
	}
	if a.cookie != nil {
		req.AddCookie(a.cookie)
	}
	if a.csrf != "" {
		req.Header.Set("X-Aegis-CSRF", a.csrf)
	}
	rec := httptest.NewRecorder()
	h.pub.ServeHTTP(rec, req)
	return rec
}

func (h *apiHarness) login(t *testing.T, username, password string) (cookie *http.Cookie, csrf string, rec *httptest.ResponseRecorder) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	rec = h.doJSON(t, http.MethodPost, "/api/v1/auth/login", string(body), reqAuth{})
	if rec.Code == http.StatusOK {
		for _, c := range rec.Result().Cookies() {
			if c.Name == adminauth.CookieName {
				cookie = c
			}
		}
		var out struct {
			CSRFToken string `json:"csrf_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		csrf = out.CSRFToken
	}
	return cookie, csrf, rec
}

func TestAdminLoginSessionCSRFAndLogout(t *testing.T) {
	h := newAPIHarness(t)

	// Unauthenticated API access is rejected.
	rec := h.doJSON(t, http.MethodGet, "/api/v1/overview", "", reqAuth{})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated overview = %d, want 401", rec.Code)
	}

	// Wrong password is rejected and audited without secrets.
	_, _, rec = h.login(t, "admin", "wrong-password")
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "test-admin-password") {
		t.Fatalf("bad login = %d %s", rec.Code, rec.Body.String())
	}
	events, _ := h.st.ListAudit(context.Background(), nil, nil, 0)
	var actions []string
	for _, ev := range events {
		actions = append(actions, ev.Action+":"+ev.Actor)
	}
	if !containsStr(actions, "admin.login_failed:admin:unknown") {
		t.Errorf("login failure not audited: %v", actions)
	}

	// Valid credentials issue an HttpOnly, SameSite=Strict cookie.
	cookie, csrf, rec := h.login(t, "admin", "test-admin-password-123")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	if cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Value == "" {
		t.Fatalf("cookie attributes wrong: %+v", cookie)
	}
	if csrf == "" {
		t.Fatal("empty CSRF token")
	}
	if strings.Contains(rec.Body.String(), "test-admin-password") {
		t.Error("login response leaked the password")
	}
	// Only a hash of the session token is stored.
	var storedHash string
	if err := h.pool.QueryRow(context.Background(), `SELECT token_hash FROM admin_sessions LIMIT 1`).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == cookie.Value || storedHash != adminauth.HashToken(cookie.Value) {
		t.Error("session token stored in plaintext or wrong hash")
	}

	// Session endpoint returns the identity and CSRF token.
	rec = h.doJSON(t, http.MethodGet, "/api/v1/auth/session", "", reqAuth{cookie: cookie})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authenticated":true`) || !strings.Contains(rec.Body.String(), csrf) {
		t.Fatalf("session = %d %s", rec.Code, rec.Body.String())
	}

	// Cookie authenticates GET requests.
	rec = h.doJSON(t, http.MethodGet, "/api/v1/overview", "", reqAuth{cookie: cookie})
	if rec.Code != http.StatusOK {
		t.Fatalf("overview with cookie = %d %s", rec.Code, rec.Body.String())
	}

	// State-changing requests with a cookie require the CSRF header.
	repoBody := `{"full_name":"acme/wipe","trigger_label":"aegisforge","default_branch":"main"}`
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", repoBody, reqAuth{cookie: cookie})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "csrf") {
		t.Fatalf("mutation without CSRF = %d %s, want 403", rec.Code, rec.Body.String())
	}
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", repoBody, reqAuth{cookie: cookie, csrf: "wrong-csrf-token"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mutation with wrong CSRF = %d, want 403", rec.Code)
	}
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", repoBody, reqAuth{cookie: cookie, csrf: csrf})
	if rec.Code != http.StatusCreated {
		t.Fatalf("mutation with CSRF = %d %s, want 201", rec.Code, rec.Body.String())
	}

	// Bearer-authenticated automation does not need a CSRF token.
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", `{"full_name":"acme/cli-added"}`, reqAuth{bearer: h.cfg.AdminToken})
	if rec.Code != http.StatusCreated {
		t.Fatalf("bearer mutation = %d %s", rec.Code, rec.Body.String())
	}

	// Logout requires CSRF, then invalidates the session.
	rec = h.doJSON(t, http.MethodPost, "/api/v1/auth/logout", "", reqAuth{cookie: cookie})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF = %d, want 403", rec.Code)
	}
	rec = h.doJSON(t, http.MethodPost, "/api/v1/auth/logout", "", reqAuth{cookie: cookie, csrf: csrf})
	if rec.Code != http.StatusOK {
		t.Fatalf("logout = %d %s", rec.Code, rec.Body.String())
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/overview", "", reqAuth{cookie: cookie})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("overview after logout = %d, want 401", rec.Code)
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/auth/session", "", reqAuth{cookie: cookie})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout = %d, want 401", rec.Code)
	}

	// Security headers are applied to UI and API responses.
	rec = h.doJSON(t, http.MethodGet, "/", "", reqAuth{})
	hd := rec.Header()
	if !strings.Contains(hd.Get("Content-Security-Policy"), "default-src 'self'") || !strings.Contains(hd.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("CSP missing: %q", hd.Get("Content-Security-Policy"))
	}
	if hd.Get("X-Frame-Options") != "DENY" || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("security headers wrong: %v", hd)
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/overview", "", reqAuth{bearer: h.cfg.AdminToken})
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("API Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

func TestAdminLoginRateLimiting(t *testing.T) {
	h := newAPIHarness(t) // MaxAttempts: 3
	for i := 0; i < 3; i++ {
		_, _, rec := h.login(t, "admin", "wrong")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	_, _, rec := h.login(t, "admin", "wrong")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("4th attempt = %d (Retry-After %q), want 429", rec.Code, rec.Header().Get("Retry-After"))
	}
	// Even the correct password is refused while locked out.
	_, _, rec = h.login(t, "admin", "test-admin-password-123")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked-out correct password = %d, want 429", rec.Code)
	}
	events, _ := h.st.ListAudit(context.Background(), nil, nil, 0)
	found := false
	for _, ev := range events {
		if ev.Action == "admin.login_rate_limited" {
			found = true
		}
	}
	if !found {
		t.Error("rate-limited login not audited")
	}
}

func TestAdminReposCRUD(t *testing.T) {
	h := newAPIHarness(t)
	bearer := h.cfg.AdminToken

	rec := h.doJSON(t, http.MethodGet, "/api/v1/repos", "", reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fixture/app") {
		t.Fatalf("list repos = %d %s", rec.Code, rec.Body.String())
	}

	// Create with custom label and branch.
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", `{"full_name":"acme/service-a","trigger_label":"af-bot","default_branch":"develop"}`, reqAuth{bearer: bearer})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create repo = %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Repo struct {
			ID            int64  `json:"id"`
			FullName      string `json:"full_name"`
			Enabled       bool   `json:"enabled"`
			TriggerLabel  string `json:"trigger_label"`
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Repo.ID == 0 || created.Repo.FullName != "acme/service-a" || !created.Repo.Enabled || created.Repo.TriggerLabel != "af-bot" || created.Repo.DefaultBranch != "develop" {
		t.Fatalf("created repo wrong: %+v", created.Repo)
	}

	// Duplicate → 409. Invalid names/branches/labels → 422.
	if rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", `{"full_name":"acme/service-a"}`, reqAuth{bearer: bearer}); rec.Code != http.StatusConflict {
		t.Errorf("duplicate repo = %d, want 409", rec.Code)
	}
	for _, body := range []string{
		`{"full_name":"no-slash"}`,
		`{"full_name":"a/b/c"}`,
		`{"full_name":"acme/../evil"}`,
		`{"full_name":"acme/x","default_branch":"../main"}`,
		`{"full_name":"acme/x","trigger_label":"   "}`,
		`{"full_name":"acme/x","default_branch":"bad branch"}`,
	} {
		if rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", body, reqAuth{bearer: bearer}); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("invalid body %s = %d, want 422 (%s)", body, rec.Code, rec.Body.String())
		}
	}

	// Defaults applied when omitted.
	rec = h.doJSON(t, http.MethodPost, "/api/v1/repos", `{"full_name":"acme/defaults"}`, reqAuth{bearer: bearer})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"trigger_label":"aegisforge"`) || !strings.Contains(rec.Body.String(), `"default_branch":"main"`) {
		t.Fatalf("default repo fields = %d %s", rec.Code, rec.Body.String())
	}

	// Disable via PATCH.
	path := "/api/v1/repos/" + itoa(created.Repo.ID)
	rec = h.doJSON(t, http.MethodPatch, path, `{"enabled":false,"trigger_label":"renamed"}`, reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) || !strings.Contains(rec.Body.String(), `"trigger_label":"renamed"`) {
		t.Fatalf("patch repo = %d %s", rec.Code, rec.Body.String())
	}
	if rec = h.doJSON(t, http.MethodPatch, "/api/v1/repos/999999", `{"enabled":false}`, reqAuth{bearer: bearer}); rec.Code != http.StatusNotFound {
		t.Errorf("patch missing repo = %d, want 404", rec.Code)
	}
	if rec = h.doJSON(t, http.MethodPatch, path, `{"default_branch":"bad branch"}`, reqAuth{bearer: bearer}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("patch bad branch = %d, want 422", rec.Code)
	}

	// Delete unused repo succeeds.
	if rec = h.doJSON(t, http.MethodDelete, path, "", reqAuth{bearer: bearer}); rec.Code != http.StatusOK {
		t.Fatalf("delete repo = %d %s", rec.Code, rec.Body.String())
	}
	// A repo with tasks cannot be deleted (history preservation) → 409.
	if _, _, err := h.engine.SubmitIssue(context.Background(), workflow.SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 77, IssueTitle: "keep history", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	}); err != nil {
		t.Fatal(err)
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/repos", "", reqAuth{bearer: bearer})
	var list struct {
		Repos []struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repos"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	var fixtureID int64
	for _, r := range list.Repos {
		if r.FullName == "fixture/app" {
			fixtureID = r.ID
		}
	}
	if rec = h.doJSON(t, http.MethodDelete, "/api/v1/repos/"+itoa(fixtureID), "", reqAuth{bearer: bearer}); rec.Code != http.StatusConflict {
		t.Fatalf("delete repo in use = %d %s, want 409", rec.Code, rec.Body.String())
	}

	// Mutations are audited.
	events, _ := h.st.ListAudit(context.Background(), nil, nil, 0)
	var acts []string
	for _, ev := range events {
		acts = append(acts, ev.Action)
	}
	for _, want := range []string{"repo.added", "repo.updated", "repo.removed"} {
		if !containsStr(acts, want) {
			t.Errorf("audit missing %s: %v", want, acts)
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func containsStr(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestModelSettingsEncryptedAndAppliedAtRuntime(t *testing.T) {
	h := newAPIHarness(t)
	bearer := h.cfg.AdminToken

	// Initial view comes from environment config (fake provider in this harness).
	rec := h.doJSON(t, http.MethodGet, "/api/v1/settings/model", "", reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("get settings = %d %s", rec.Code, rec.Body.String())
	}
	var view struct {
		Provider           string            `json:"provider"`
		BaseURL            string            `json:"base_url"`
		Models             map[string]string `json:"models"`
		APIKeyConfigured   bool              `json:"api_key_configured"`
		APIKeyLast4        string            `json:"api_key_last4"`
		Source             string            `json:"source"`
		AvailableProviders []string          `json:"available_providers"`
		UpdatedBy          string            `json:"updated_by"`
		UpdatedAt          *time.Time        `json:"updated_at"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view.Source != "environment" || view.Provider != "fake" || view.APIKeyConfigured {
		t.Fatalf("env view wrong: %+v", view)
	}
	if !containsStr(view.AvailableProviders, "openrouter") || !containsStr(view.AvailableProviders, "fake") {
		t.Errorf("available providers wrong: %v", view.AvailableProviders)
	}

	// Validation failures.
	for _, body := range []string{
		`{"provider":"bogus","models":{"architect":"m","developer":"m","qa":"m"},"api_key":"sk-12345678"}`,
		`{"provider":"openrouter","models":{"architect":"m","developer":"m","qa":"m"}}`, // no key anywhere
		`{"provider":"openai","base_url":"ftp://x","models":{"architect":"m","developer":"m","qa":"m"},"api_key":"sk-12345678"}`,
		`{"provider":"openai","models":{"architect":"m","developer":"","qa":"m"},"api_key":"sk-12345678"}`,
		`{"provider":"openai","models":{"architect":"m","developer":"m","qa":"m"},"api_key":"short"}`,
	} {
		rec = h.doJSON(t, http.MethodPut, "/api/v1/settings/model", body, reqAuth{bearer: bearer})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("invalid settings %s = %d (%s), want 422", body, rec.Code, rec.Body.String())
		}
	}

	// A fake upstream OpenAI-compatible endpoint captures what the gateway sends.
	var mu sync.Mutex
	var lastAuth, lastModel string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastAuth = r.Header.Get("Authorization")
		var body struct {
			Model string `json:"model"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		lastModel = body.Model
		mu.Unlock()
		if r.URL.Path != "/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"id":"cmpl-1","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"configured provider works"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer llm.Close()

	secretKey := "sk-test-secret-key-12345"
	update := `{"provider":"openai","base_url":"` + llm.URL + `","models":{"architect":"m/arch","developer":"m/dev","qa":"m/qa"},"api_key":"` + secretKey + `"}`
	rec = h.doJSON(t, http.MethodPut, "/api/v1/settings/model", update, reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secretKey) {
		t.Fatal("PUT response leaked the API key")
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view.Source != "database" || view.Provider != "openai" || !view.APIKeyConfigured || view.APIKeyLast4 != "2345" || view.Models["developer"] != "m/dev" || view.BaseURL != llm.URL {
		t.Fatalf("updated view wrong: %+v", view)
	}
	if view.UpdatedBy != "admin:token" || view.UpdatedAt == nil {
		t.Errorf("update metadata missing: %+v", view)
	}
	// GET never returns the key.
	rec = h.doJSON(t, http.MethodGet, "/api/v1/settings/model", "", reqAuth{bearer: bearer})
	if strings.Contains(rec.Body.String(), secretKey) {
		t.Fatal("GET settings leaked the API key")
	}
	// At rest the key is encrypted: neither the plaintext, nor its ciphertext
	// as raw string, should appear in the settings row.
	var stored []byte
	if err := h.pool.QueryRow(context.Background(), `SELECT value FROM settings WHERE key='model'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(secretKey)) {
		t.Fatal("API key stored in plaintext in the settings table")
	}
	if !bytes.Contains(stored, []byte("api_key")) || !bytes.Contains(stored, []byte("ciphertext")) {
		t.Fatalf("encrypted key envelope missing: %s", stored)
	}
	// Audit event exists and carries no key material.
	events, _ := h.st.ListAudit(context.Background(), nil, nil, 0)
	foundAudit := false
	for _, ev := range events {
		if ev.Action == "settings.model_updated" {
			foundAudit = true
			if strings.Contains(string(ev.Payload), secretKey) {
				t.Error("audit payload leaked the API key")
			}
		}
	}
	if !foundAudit {
		t.Error("settings.model_updated not audited")
	}

	// The gateway is now reconfigured: an internal model call reaches the
	// upstream with the new key and the architect model.
	_, run, err := h.engine.SubmitIssue(context.Background(), workflow.SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 31, IssueTitle: "settings test", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkRunStarted(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	modelBody := map[string]any{
		"role":     "architect",
		"messages": []map[string]string{{"role": "system", "content": "AEGIS_ROLE: architect"}, {"role": "user", "content": "hello"}},
		"tools":    []map[string]any{},
	}
	tok := h.mintToken(t, run.ID.String(), "architect")
	rec = h.internalPost(t, run.ID.String(), "model/complete", tok, modelBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("model complete via configured provider = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "configured provider works") {
		t.Errorf("unexpected completion: %s", rec.Body.String())
	}
	mu.Lock()
	gotAuth, gotModel := lastAuth, lastModel
	mu.Unlock()
	if gotAuth != "Bearer "+secretKey || gotModel != "m/arch" {
		t.Fatalf("upstream saw auth=%q model=%q", gotAuth, gotModel)
	}

	// Updating models without re-entering the key keeps the stored key.
	update2 := `{"provider":"openai","base_url":"` + llm.URL + `","models":{"architect":"m/arch2","developer":"m/dev2","qa":"m/qa2"}}`
	rec = h.doJSON(t, http.MethodPut, "/api/v1/settings/model", update2, reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("put settings without key = %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if !view.APIKeyConfigured || view.APIKeyLast4 != "2345" || view.Models["qa"] != "m/qa2" {
		t.Fatalf("key not retained on model-only update: %+v", view)
	}
	tok2 := h.mintToken(t, run.ID.String(), "qa")
	rec = h.internalPost(t, run.ID.String(), "model/complete", tok2, map[string]any{
		"role": "qa", "messages": []map[string]string{{"role": "system", "content": "AEGIS_ROLE: qa"}, {"role": "user", "content": "hi"}}, "tools": []map[string]any{},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("qa model call = %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotAuth2, gotModel2 := lastAuth, lastModel
	mu.Unlock()
	if gotAuth2 != "Bearer "+secretKey || gotModel2 != "m/qa2" {
		t.Fatalf("upstream after update saw auth=%q model=%q", gotAuth2, gotModel2)
	}
}

func TestOverviewAnalyticsRunsListAndRunActivity(t *testing.T) {
	h := newAPIHarness(t)
	bearer := h.cfg.AdminToken
	ctx := context.Background()

	// Completed run with model calls and tool invocations.
	task1, run1, err := h.engine.SubmitIssue(ctx, workflow.SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 41, IssueTitle: "Completed task", RequestedBy: "alice", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.st.MarkRunStarted(ctx, run1.ID)
	_ = h.st.RecordModelCall(ctx, store.ModelCallRecord{RunID: run1.ID, Role: "architect", Provider: "fake", Model: "m", RequestID: "r1", PromptTokens: 100, CompletionTokens: 50, CostUSD: 0.01, DurationMS: 120, FinishReason: "stop"})
	_ = h.st.RecordModelCall(ctx, store.ModelCallRecord{RunID: run1.ID, Role: "developer", Provider: "fake", Model: "m", RequestID: "r2", PromptTokens: 200, CompletionTokens: 80, CostUSD: 0.02, DurationMS: 250, FinishReason: "tool_calls"})
	_ = h.st.RecordToolInvocation(ctx, store.ToolInvocationRecord{RunID: run1.ID, Role: "developer", Tool: "write_file", Arguments: []byte(`{"path":"calc/calc.go"}`), OK: true, DurationMS: 12, OutputBytes: 30})
	_ = h.st.RecordToolInvocation(ctx, store.ToolInvocationRecord{RunID: run1.ID, Role: "qa", Tool: "run_command", Arguments: []byte(`{"argv":["go","test","./..."]}`), OK: false, ErrorCode: "command_not_allowed", DurationMS: 1})
	if err := h.st.FinishRun(ctx, h.pool, run1.ID, store.RunSucceeded, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = h.st.SetTaskPR(ctx, h.pool, task1.ID, 7, "https://github.example/fixture/app/pull/7", "deadbeef")
	_ = h.st.SetRunQAIterations(ctx, run1.ID, 1)

	// An active run currently developing.
	_, run2, err := h.engine.SubmitIssue(ctx, workflow.SubmitIssueInput{
		RepoFullName: "fixture/app", IssueNumber: 42, IssueTitle: "In progress task", RequestedBy: "bob", Source: "manual", BaseRef: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.st.MarkRunStarted(ctx, run2.ID)
	_ = h.st.SetRunStep(ctx, run2.ID, "developing")

	// ---- overview ----
	rec := h.doJSON(t, http.MethodGet, "/api/v1/overview", "", reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("overview = %d %s", rec.Code, rec.Body.String())
	}
	var ov struct {
		GeneratedAt   string `json:"generated_at"`
		ModelProvider string `json:"model_provider"`
		Counts        struct {
			TasksByStatus []struct {
				Status string `json:"status"`
				Count  int    `json:"count"`
			} `json:"tasks_by_status"`
			RunsByStatus []struct {
				Status string `json:"status"`
				Count  int    `json:"count"`
			} `json:"runs_by_status"`
		} `json:"counts"`
		Today struct {
			Day             string  `json:"day"`
			SpendUSD        float64 `json:"spend_usd"`
			ModelCalls      int     `json:"model_calls"`
			ToolCalls       int     `json:"tool_calls"`
			RunsStarted     int     `json:"runs_started"`
			DailyBudgetUSD  float64 `json:"daily_budget_usd"`
			BudgetRemaining float64 `json:"budget_remaining_usd"`
		} `json:"today"`
		ActiveRuns []map[string]any `json:"active_runs"`
		RecentRuns []map[string]any `json:"recent_runs"`
		Daily      []struct {
			Day         string  `json:"day"`
			RunsStarted int     `json:"runs_started"`
			ModelCalls  int     `json:"model_calls"`
			SpendUSD    float64 `json:"spend_usd"`
			ToolCalls   int     `json:"tool_calls"`
		} `json:"daily"`
		Roles []store.RoleStats `json:"roles"`
		Tools []store.ToolStat  `json:"tools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	if ov.GeneratedAt == "" || ov.ModelProvider != "fake" {
		t.Errorf("overview metadata wrong: %+v", ov)
	}
	taskStatuses := map[string]int{}
	for _, s := range ov.Counts.TasksByStatus {
		taskStatuses[s.Status] = s.Count
	}
	if taskStatuses["pr_opened"] != 1 || taskStatuses["queued"] != 1 {
		t.Errorf("task status counts wrong: %v", taskStatuses)
	}
	if ov.Today.ModelCalls != 2 || ov.Today.ToolCalls != 2 || ov.Today.RunsStarted != 2 || ov.Today.DailyBudgetUSD != 10 {
		t.Errorf("today stats wrong: %+v", ov.Today)
	}
	if diff := ov.Today.SpendUSD - 0.03; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("today spend = %v, want 0.03", ov.Today.SpendUSD)
	}
	if diff := ov.Today.BudgetRemaining - 9.97; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("budget remaining = %v, want 9.97", ov.Today.BudgetRemaining)
	}
	if len(ov.ActiveRuns) != 1 {
		t.Fatalf("active runs = %d, want 1", len(ov.ActiveRuns))
	}
	if ov.ActiveRuns[0]["step"] != "developing" || ov.ActiveRuns[0]["issue_number"].(float64) != 42 {
		t.Errorf("active run wrong: %v", ov.ActiveRuns[0])
	}
	if len(ov.RecentRuns) != 2 {
		t.Errorf("recent runs = %d, want 2", len(ov.RecentRuns))
	}
	if len(ov.Daily) != 14 {
		t.Fatalf("daily points = %d, want 14", len(ov.Daily))
	}
	last := ov.Daily[len(ov.Daily)-1]
	if last.Day != ov.Today.Day || last.ModelCalls != 2 || last.RunsStarted != 2 || last.ToolCalls != 2 {
		t.Errorf("today's daily bucket wrong: %+v (today day %s)", last, ov.Today.Day)
	}
	if diff := last.SpendUSD - 0.03; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("daily spend = %v, want 0.03", last.SpendUSD)
	}
	roles := map[string]store.RoleStats{}
	for _, r := range ov.Roles {
		roles[r.Role] = r
	}
	if roles["architect"].ModelCalls != 1 || roles["developer"].ModelCalls != 1 || roles["developer"].ToolCalls != 1 {
		t.Errorf("role stats wrong: %+v", roles)
	}
	if roles["qa"].ToolCalls != 1 || roles["qa"].ToolDenials != 1 {
		t.Errorf("qa role stats wrong: %+v", roles["qa"])
	}
	if len(ov.Tools) != 2 {
		t.Errorf("tool stats = %+v", ov.Tools)
	}

	// ---- runs list ----
	rec = h.doJSON(t, http.MethodGet, "/api/v1/runs?active=true", "", reqAuth{bearer: bearer})
	var runsResp struct {
		Runs []map[string]any `json:"runs"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &runsResp)
	if rec.Code != http.StatusOK || len(runsResp.Runs) != 1 || runsResp.Runs[0]["id"] != run2.ID.String() {
		t.Errorf("active runs list = %d %+v", rec.Code, runsResp.Runs)
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/runs?limit=10", "", reqAuth{bearer: bearer})
	_ = json.Unmarshal(rec.Body.Bytes(), &runsResp)
	if len(runsResp.Runs) != 2 {
		t.Errorf("all runs list = %d entries, want 2", len(runsResp.Runs))
	}

	// ---- run detail + activity ----
	rec = h.doJSON(t, http.MethodGet, "/api/v1/runs/"+run1.ID.String(), "", reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("run detail = %d %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		Run           map[string]any `json:"run"`
		Task          map[string]any `json:"task"`
		AgentActivity struct {
			ModelCallsByRole []store.RoleStats `json:"model_calls_by_role"`
			RecentTools      []struct {
				Role      string `json:"role"`
				Tool      string `json:"tool"`
				OK        bool   `json:"ok"`
				ErrorCode string `json:"error_code"`
				Arguments any    `json:"arguments"`
			} `json:"recent_tools"`
		} `json:"agent_activity"`
		Artifacts []map[string]any `json:"artifacts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode run detail: %v", err)
	}
	if detail.Task["pr_number"].(float64) != 7 || detail.Task["head_sha"] != "deadbeef" {
		t.Errorf("task PR fields wrong: %v", detail.Task)
	}
	// architect + developer model calls, plus qa (tool activity only).
	if len(detail.AgentActivity.ModelCallsByRole) != 3 {
		t.Errorf("model calls by role = %+v", detail.AgentActivity.ModelCallsByRole)
	}
	for _, rs := range detail.AgentActivity.ModelCallsByRole {
		if rs.Role == "qa" && (rs.ModelCalls != 0 || rs.ToolCalls != 1 || rs.ToolDenials != 1) {
			t.Errorf("qa activity wrong: %+v", rs)
		}
	}
	if len(detail.AgentActivity.RecentTools) != 2 {
		t.Errorf("recent tools = %+v", detail.AgentActivity.RecentTools)
	}
	for _, tool := range detail.AgentActivity.RecentTools {
		if tool.Tool == "write_file" {
			args, ok := tool.Arguments.(map[string]any)
			if !ok || args["path"] != "calc/calc.go" || !tool.OK {
				t.Errorf("write_file tool row wrong: %+v", tool)
			}
		}
		if tool.Tool == "run_command" && (tool.OK || tool.ErrorCode != "command_not_allowed") {
			t.Errorf("run_command tool row wrong: %+v", tool)
		}
	}
	rec = h.doJSON(t, http.MethodGet, "/api/v1/runs/"+run1.ID.String()+"/activity", "", reqAuth{bearer: bearer})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "model_calls_by_role") {
		t.Errorf("run activity = %d %s", rec.Code, rec.Body.String())
	}
	if rec = h.doJSON(t, http.MethodGet, "/api/v1/runs/"+uuid.NewString(), "", reqAuth{bearer: bearer}); rec.Code != http.StatusNotFound {
		t.Errorf("unknown run = %d, want 404", rec.Code)
	}
}

func TestPublicUIAndUnknownAPIRoutes(t *testing.T) {
	h := newAPIHarness(t)
	rec := h.doJSON(t, http.MethodGet, "/", "", reqAuth{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), `<div id="root"`) {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// SPA deep link.
	rec = h.doJSON(t, http.MethodGet, "/runs/some-run-id", "", reqAuth{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<div id="root"`) {
		t.Fatalf("SPA fallback = %d", rec.Code)
	}
	// Unknown API route returns JSON 404, not the SPA.
	rec = h.doJSON(t, http.MethodGet, "/api/v1/does-not-exist", "", reqAuth{})
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("unknown API route = %d %s", rec.Code, rec.Body.String())
	}
	// Health endpoints are unaffected.
	rec = h.doJSON(t, http.MethodGet, "/healthz", "", reqAuth{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("healthz = %d %s", rec.Code, rec.Body.String())
	}
}

// keep time import used if assertions above change
var _ = time.Now
