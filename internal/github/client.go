package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ClientImpl is the real GitHub REST API client.
type ClientImpl struct {
	baseURL string
	http    *http.Client
	tokens  TokenSource
}

// NewClient constructs a real GitHub client. baseURL defaults to
// https://api.github.com when empty.
func NewClient(baseURL string, tokens TokenSource) *ClientImpl {
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	return &ClientImpl{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 60 * time.Second},
		tokens:  tokens,
	}
}

// APIError is returned for non-2xx GitHub API responses.
type APIError struct {
	Status  int
	Message string
	Method  string
	Path    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github %s %s: status %d: %s", e.Method, e.Path, e.Status, e.Message)
}

func (c *ClientImpl) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("github token: %w", err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "aegisforge-control-plane")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("github %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		var envelope struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &envelope) == nil && envelope.Message != "" {
			msg = envelope.Message
		}
		apiErr := &APIError{Status: resp.StatusCode, Message: msg, Method: method, Path: path}
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %w", ErrNotFound, apiErr)
		}
		return apiErr
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("github %s %s: decode response: %w", method, path, err)
		}
	}
	return nil
}

// GetIssue fetches an issue.
func (c *ClientImpl) GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error) {
	var raw struct {
		Number  int    `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Labels  []struct {
			Name string `json:"name"`
		} `json:"labels"`
		PullRequest *json.RawMessage `json:"pull_request"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number), nil, &raw); err != nil {
		return Issue{}, err
	}
	iss := Issue{Number: raw.Number, Title: raw.Title, Body: raw.Body, URL: raw.HTMLURL, State: raw.State, IsPullRequest: raw.PullRequest != nil}
	for _, l := range raw.Labels {
		iss.Labels = append(iss.Labels, l.Name)
	}
	return iss, nil
}

// GetRef resolves a branch head to its commit SHA.
func (c *ClientImpl) GetRef(ctx context.Context, owner, repo string, branch string) (string, error) {
	ref := strings.TrimPrefix(branch, "refs/")
	ref = strings.TrimPrefix(ref, "heads/")
	var raw struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/git/ref/heads/%s", owner, repo, url.PathEscape(ref)), nil, &raw); err != nil {
		return "", err
	}
	if raw.Object.SHA == "" {
		return "", fmt.Errorf("github: empty ref sha for %s/%s@%s", owner, repo, ref)
	}
	return raw.Object.SHA, nil
}

// GetRepoContent reads a file at a ref via the contents API.
func (c *ClientImpl) GetRepoContent(ctx context.Context, owner, repo, path, ref string) ([]byte, bool, error) {
	var raw struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		Size     int    `json:"size"`
	}
	endpoint := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", owner, repo, escapePath(path), url.QueryEscape(ref))
	err := c.do(ctx, http.MethodGet, endpoint, nil, &raw)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if raw.Encoding != "base64" {
		return nil, false, fmt.Errorf("github: unsupported content encoding %q for %s", raw.Encoding, path)
	}
	clean := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' {
			return -1
		}
		return r
	}, raw.Content)
	data, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		return nil, false, fmt.Errorf("github: decode content %s: %w", path, err)
	}
	return data, true, nil
}

// GetPermission returns the repository permission level for username
// ("admin", "maintain", "write", "triage", "read", "none").
func (c *ClientImpl) GetPermission(ctx context.Context, owner, repo, username string) (string, error) {
	var raw struct {
		Permission string `json:"permission"`
		RoleName   string `json:"role_name"`
	}
	err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/collaborators/%s/permission", owner, repo, url.PathEscape(username)), nil, &raw)
	if errors.Is(err, ErrNotFound) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	if raw.Permission != "" {
		return raw.Permission, nil
	}
	if raw.RoleName != "" {
		return raw.RoleName, nil
	}
	return "none", nil
}

// DownloadTarball streams the repository tarball at ref. The token stays in
// the control plane; the sandbox never sees it.
func (c *ClientImpl) DownloadTarball(ctx context.Context, owner, repo, ref string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s/tarball/%s", c.baseURL, owner, repo, url.PathEscape(ref)), nil)
	if err != nil {
		return nil, err
	}
	tok, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("github token: %w", err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "aegisforge-control-plane")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github tarball %s/%s@%s: %w", owner, repo, ref, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw)), Method: http.MethodGet, Path: "/tarball"}
	}
	const maxTarball = 128 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTarball+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxTarball {
		return nil, errors.New("github: repository tarball exceeds 128 MiB limit")
	}
	return data, nil
}

// CreatePullRequest creates a commit on top of BaseSHA containing exactly the
// requested file changes, pushes it to a new branch, and opens the pull
// request. It never merges. The operation is idempotent: if an open PR for the
// branch already exists (e.g. after a worker retry) it is returned as-is.
func (c *ClientImpl) CreatePullRequest(ctx context.Context, req CreatePRRequest) (PRResult, error) {
	repoPath := fmt.Sprintf("/repos/%s/%s", req.Owner, req.Repo)

	// Idempotency: reuse an already-open PR for this branch.
	var existing []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	q := url.Values{}
	q.Set("head", req.Owner+":"+req.Branch)
	q.Set("state", "open")
	if err := c.do(ctx, http.MethodGet, repoPath+"/pulls?"+q.Encode(), nil, &existing); err != nil {
		return PRResult{}, err
	}
	if len(existing) > 0 {
		return PRResult{Number: existing[0].Number, URL: existing[0].HTMLURL, HeadSHA: existing[0].Head.SHA, Branch: req.Branch, AlreadyExisted: true}, nil
	}

	type treeEntry struct {
		Path string  `json:"path"`
		Mode string  `json:"mode"`
		Type string  `json:"type"`
		SHA  *string `json:"sha"`
	}
	entries := make([]treeEntry, 0, len(req.Files))
	for _, f := range req.Files {
		if f.Delete {
			entries = append(entries, treeEntry{Path: f.Path, Mode: "100644", Type: "blob", SHA: nil})
			continue
		}
		var blob struct {
			SHA string `json:"sha"`
		}
		if err := c.do(ctx, http.MethodPost, repoPath+"/git/blobs", map[string]any{
			"content":  base64.StdEncoding.EncodeToString(f.Content),
			"encoding": "base64",
		}, &blob); err != nil {
			return PRResult{}, err
		}
		if blob.SHA == "" {
			return PRResult{}, errors.New("github: empty blob sha")
		}
		entries = append(entries, treeEntry{Path: f.Path, Mode: "100644", Type: "blob", SHA: &blob.SHA})
	}

	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, repoPath+"/git/trees", map[string]any{
		"base_tree": req.BaseSHA,
		"tree":      entries,
	}, &tree); err != nil {
		return PRResult{}, err
	}

	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.do(ctx, http.MethodPost, repoPath+"/git/commits", map[string]any{
		"message": req.CommitMessage,
		"tree":    tree.SHA,
		"parents": []string{req.BaseSHA},
	}, &commit); err != nil {
		return PRResult{}, err
	}

	// Create the branch. If it already exists (a previous attempt crashed
	// after creating the ref), reuse its head.
	var refResp struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := c.do(ctx, http.MethodPost, repoPath+"/git/refs", map[string]any{
		"ref": "refs/heads/" + req.Branch,
		"sha": commit.SHA,
	}, &refResp)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity {
			if refErr := c.do(ctx, http.MethodGet, repoPath+"/git/ref/heads/"+url.PathEscape(req.Branch), nil, &refResp); refErr != nil {
				return PRResult{}, refErr
			}
		} else {
			return PRResult{}, err
		}
	}

	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := c.do(ctx, http.MethodPost, repoPath+"/pulls", map[string]any{
		"title": req.Title,
		"body":  req.Body,
		"head":  req.Branch,
		"base":  req.BaseRef,
	}, &pr); err != nil {
		return PRResult{}, err
	}
	if len(req.Labels) > 0 {
		// Best effort: a labelling failure must not hide an opened PR.
		_ = c.do(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/labels", repoPath, pr.Number), map[string]any{"labels": req.Labels}, nil)
	}
	headSHA := pr.Head.SHA
	if headSHA == "" {
		headSHA = commit.SHA
	}
	return PRResult{Number: pr.Number, URL: pr.HTMLURL, HeadSHA: headSHA, Branch: req.Branch}, nil
}

// CommentOnIssue posts a comment to an issue or pull request.
func (c *ClientImpl) CommentOnIssue(ctx context.Context, owner, repo string, number int, body string) error {
	return c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number), map[string]any{"body": body}, nil)
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
