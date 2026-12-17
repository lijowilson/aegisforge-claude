package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FakeBaseSHA is the synthetic base commit SHA used by the fake client.
const FakeBaseSHA = "1111111111111111111111111111111111111111"

// FakeSpec describes one repository served by FakeClient.
type FakeSpec struct {
	FullName      string
	Dir           string
	DefaultBranch string
}

type fakeRepo struct {
	spec FakeSpec
	sha  string
}

// FakePR is a pull request recorded by the fake client.
type FakePR struct {
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Branch    string    `json:"branch"`
	BaseRef   string    `json:"base_ref"`
	HeadSHA   string    `json:"head_sha"`
	Files     []string  `json:"files"`
	Labels    []string  `json:"labels"`
	CreatedAt time.Time `json:"created_at"`
}

// FakeClient is an in-memory GitHub used for local demos and integration
// tests. It serves repository tarballs from local fixture directories.
type FakeClient struct {
	mu          sync.Mutex
	repos       map[string]*fakeRepo
	issues      map[string]map[int]Issue
	permissions map[string]map[string]string
	defaultPerm string
	prs         []FakePR
	comments    map[string][]string
	nextPR      int
}

// NewFake builds a FakeClient from fixture specs.
func NewFake(specs []FakeSpec, defaultPermission string) *FakeClient {
	f := &FakeClient{
		repos:       map[string]*fakeRepo{},
		issues:      map[string]map[int]Issue{},
		permissions: map[string]map[string]string{},
		defaultPerm: defaultPermission,
		nextPR:      100,
		comments:    map[string][]string{},
	}
	for _, s := range specs {
		dir, err := filepath.Abs(s.Dir)
		if err != nil {
			dir = s.Dir
		}
		sha := FakeBaseSHA
		if abs, err := filepath.Abs(s.Dir); err == nil {
			sum := sha1.Sum([]byte(abs)) // stable per fixture path
			sha = hex.EncodeToString(sum[:])
		}
		branch := s.DefaultBranch
		if branch == "" {
			branch = "main"
		}
		f.repos[s.FullName] = &fakeRepo{spec: FakeSpec{FullName: s.FullName, Dir: dir, DefaultBranch: branch}, sha: sha}
	}
	return f
}

// SetPermission overrides a user's permission on a repo.
func (f *FakeClient) SetPermission(repo, user, perm string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.permissions[repo] == nil {
		f.permissions[repo] = map[string]string{}
	}
	f.permissions[repo][user] = perm
}

// SetIssue installs an issue in the fake for manual submission flows.
func (f *FakeClient) SetIssue(repo string, iss Issue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.issues[repo] == nil {
		f.issues[repo] = map[int]Issue{}
	}
	f.issues[repo][iss.Number] = iss
}

// PullRequests returns a snapshot of all fake PRs.
func (f *FakeClient) PullRequests() []FakePR {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]FakePR, len(f.prs))
	copy(out, f.prs)
	return out
}

// Comments returns comments recorded for an issue.
func (f *FakeClient) Comments(repo string, number int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%s#%d", repo, number)
	out := make([]string, len(f.comments[key]))
	copy(out, f.comments[key])
	return out
}

// GetIssue implements Client.
func (f *FakeClient) GetIssue(_ context.Context, owner, repo string, number int) (Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	iss, ok := f.issues[owner+"/"+repo][number]
	if !ok {
		return Issue{}, ErrNotFound
	}
	return iss, nil
}

// GetRef implements Client and returns the fixture's synthetic base SHA.
func (f *FakeClient) GetRef(_ context.Context, owner, repo, branch string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.repos[owner+"/"+repo]
	if !ok {
		return "", ErrNotFound
	}
	return r.sha, nil
}

// GetRepoContent implements Client by reading the fixture directory.
func (f *FakeClient) GetRepoContent(_ context.Context, owner, repo, path, _ string) ([]byte, bool, error) {
	f.mu.Lock()
	r, ok := f.repos[owner+"/"+repo]
	f.mu.Unlock()
	if !ok {
		return nil, false, ErrNotFound
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return nil, false, nil
	}
	data, err := os.ReadFile(filepath.Join(r.spec.Dir, clean))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

// GetPermission implements Client.
func (f *FakeClient) GetPermission(_ context.Context, owner, repo, username string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	full := owner + "/" + repo
	if p, ok := f.permissions[full][username]; ok {
		return p, nil
	}
	return f.defaultPerm, nil
}

// DownloadTarball implements Client by tarring the fixture directory.
func (f *FakeClient) DownloadTarball(_ context.Context, owner, repo, _ string) ([]byte, error) {
	f.mu.Lock()
	r, ok := f.repos[owner+"/"+repo]
	f.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	// GitHub tarballs wrap every entry in "<owner>-<repo>-<sha>/".
	prefix := fmt.Sprintf("%s-%s-%s", owner, repo, r.sha)
	return tarGzDir(r.spec.Dir, prefix)
}

// CreatePullRequest implements Client and records the PR in memory.
func (f *FakeClient) CreatePullRequest(_ context.Context, req CreatePRRequest) (PRResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	full := req.Owner + "/" + req.Repo
	if _, ok := f.repos[full]; !ok {
		return PRResult{}, ErrNotFound
	}
	for _, pr := range f.prs {
		if pr.Repo == full && pr.Branch == req.Branch {
			return PRResult{Number: pr.Number, URL: pr.URL, HeadSHA: pr.HeadSHA, Branch: pr.Branch, AlreadyExisted: true}, nil
		}
	}
	h := sha1.New()
	h.Write([]byte(req.Branch))
	var names []string
	for _, fc := range req.Files {
		names = append(names, fc.Path)
		h.Write([]byte(fc.Path))
		if fc.Delete {
			h.Write([]byte("D"))
		} else {
			h.Write([]byte("M"))
			h.Write(fc.Content)
		}
	}
	sort.Strings(names)
	head := hex.EncodeToString(h.Sum(nil))
	f.nextPR++
	pr := FakePR{
		Repo: full, Number: f.nextPR, URL: fmt.Sprintf("https://github.example/%s/pull/%d", full, f.nextPR),
		Title: req.Title, Body: req.Body, Branch: req.Branch, BaseRef: req.BaseRef, HeadSHA: head,
		Files: names, Labels: req.Labels, CreatedAt: time.Now().UTC(),
	}
	f.prs = append(f.prs, pr)
	return PRResult{Number: pr.Number, URL: pr.URL, HeadSHA: head, Branch: pr.Branch}, nil
}

// CommentOnIssue implements Client.
func (f *FakeClient) CommentOnIssue(_ context.Context, owner, repo string, number int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	f.comments[key] = append(f.comments[key], body)
	return nil
}

func tarGzDir(dir, prefix string) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, ".git/") || strings.Contains(rel, "/.git/") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hdr := &tar.Header{Name: prefix + "/" + rel, Mode: 0o644, Size: int64(len(data)), ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err = tw.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
