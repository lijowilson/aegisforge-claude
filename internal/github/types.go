// Package github wraps every GitHub interaction behind one interface. The
// interface intentionally has NO merge, approve, or deployment method: the
// control plane cannot merge a pull request even if it wanted to.
package github

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a GitHub resource does not exist.
var ErrNotFound = errors.New("github: not found")

// Issue is the subset of a GitHub issue AegisForge consumes.
type Issue struct {
	Number        int
	Title         string
	Body          string
	URL           string
	State         string
	Labels        []string
	IsPullRequest bool
}

// FileChange is one file added, modified, or deleted in a pull request commit.
type FileChange struct {
	Path    string
	Content []byte
	Delete  bool
}

// CreatePRRequest describes a complete, scoped pull request.
type CreatePRRequest struct {
	Owner         string
	Repo          string
	BaseSHA       string
	BaseRef       string // branch name, e.g. "main"
	Branch        string // head branch to create, e.g. "aegisforge/issue-12-abcd1234"
	CommitMessage string
	Title         string
	Body          string
	Files         []FileChange
	Labels        []string
}

// PRResult is the identity of the opened pull request.
type PRResult struct {
	Number         int
	URL            string
	HeadSHA        string
	Branch         string
	AlreadyExisted bool
}

// Client is the complete set of GitHub operations available to AegisForge.
//
// SECURITY INVARIANT: there is deliberately no Merge, Approve, AutoMerge, or
// Deploy method here. Human review and merge are mandatory.
type Client interface {
	GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error)
	GetRef(ctx context.Context, owner, repo string, branch string) (sha string, err error)
	GetRepoContent(ctx context.Context, owner, repo, path, ref string) (content []byte, found bool, err error)
	GetPermission(ctx context.Context, owner, repo, username string) (permission string, err error)
	DownloadTarball(ctx context.Context, owner, repo, ref string) ([]byte, error)
	CreatePullRequest(ctx context.Context, req CreatePRRequest) (PRResult, error)
	CommentOnIssue(ctx context.Context, owner, repo string, number int, body string) error
}

// TokenSource supplies an installation or personal access token per request.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a TokenSource for a fixed personal access token.
type StaticToken string

// Token returns the static token.
func (t StaticToken) Token(context.Context) (string, error) { return string(t), nil }

// compile-time check.
var _ Client = (*ClientImpl)(nil)

// Clock is injectable for tests.
type Clock func() time.Time
