package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// TestNoMergeCapability is a security regression test: the GitHub client
// interface must never expose merge, approval, auto-merge, or deployment
// operations, and the package source must not call GitHub's merge endpoint.
func TestNoMergeCapability(t *testing.T) {
	iface := reflect.TypeOf((*Client)(nil)).Elem()
	forbidden := []string{"merge", "approve", "automerge", "auto_merge", "deploy", "release"}
	for i := 0; i < iface.NumMethod(); i++ {
		name := strings.ToLower(iface.Method(i).Name)
		for _, bad := range forbidden {
			if strings.Contains(name, bad) {
				t.Errorf("github.Client must not expose %q (found %s)", bad, iface.Method(i).Name)
			}
		}
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ToLower(string(src))
		for _, bad := range []string{"/merge", "merge_pull_request", "enable_auto_merge"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s references forbidden GitHub merge API %q", name, bad)
			}
		}
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	secret := "s3cr3t"
	body := []byte(`{"action":"opened"}`)
	sig := SignWebhookPayload(secret, body)
	if !VerifyWebhookSignature(secret, body, sig) {
		t.Fatal("valid signature rejected")
	}
	if VerifyWebhookSignature(secret, []byte(`{"action":"closed"}`), sig) {
		t.Fatal("tampered body accepted")
	}
	if VerifyWebhookSignature("other", body, sig) {
		t.Fatal("wrong secret accepted")
	}
	if VerifyWebhookSignature("", body, sig) {
		t.Fatal("empty secret accepted")
	}
	if VerifyWebhookSignature(secret, body, strings.TrimPrefix(sig, "sha256=")) {
		t.Fatal("missing algorithm prefix accepted")
	}
	if VerifyWebhookSignature(secret, body, "sha256=zzzz") {
		t.Fatal("malformed hex accepted")
	}
}

func TestRealClientIssueRefContentPermission(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotAccept, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		mu.Unlock()
		switch {
		case r.URL.Path == "/repos/o/r/issues/7":
			_, _ = io.WriteString(w, `{"number":7,"title":"Add multiply","body":"please","html_url":"https://github.com/o/r/issues/7","state":"open","labels":[{"name":"aegisforge"}]}`)
		case r.URL.Path == "/repos/o/r/git/ref/heads/main":
			_, _ = io.WriteString(w, `{"object":{"sha":"abc123"}}`)
		case r.URL.Path == "/repos/o/r/contents/aegisforge.yaml":
			_, _ = io.WriteString(w, `{"content":"dmVyc2lvbjogMQo=","encoding":"base64","size":11}`)
		case r.URL.Path == "/repos/o/r/collaborators/alice/permission":
			_, _ = io.WriteString(w, `{"permission":"write","role_name":"write"}`)
		case r.URL.Path == "/repos/o/r/collaborators/mallory/permission":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case r.URL.Path == "/repos/o/r/contents/missing.yaml":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, StaticToken("tok-123"))

	iss, err := c.GetIssue(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	if iss.Title != "Add multiply" || iss.IsPullRequest || len(iss.Labels) != 1 || iss.Labels[0] != "aegisforge" {
		t.Errorf("issue parse wrong: %+v", iss)
	}
	if gotAuth != "Bearer tok-123" || gotAccept != "application/vnd.github+json" {
		t.Errorf("headers wrong: auth=%q accept=%q", gotAuth, gotAccept)
	}
	sha, err := c.GetRef(context.Background(), "o", "r", "heads/main")
	if err != nil || sha != "abc123" {
		t.Fatalf("GetRef = %q, %v", sha, err)
	}
	content, found, err := c.GetRepoContent(context.Background(), "o", "r", "aegisforge.yaml", "abc123")
	if err != nil || !found || string(content) != "version: 1\n" {
		t.Fatalf("GetRepoContent = %q, %v, %v", content, found, err)
	}
	if _, found, err := c.GetRepoContent(context.Background(), "o", "r", "missing.yaml", "abc123"); err != nil || found {
		t.Fatalf("missing content should be found=false, err=nil; got %v %v", found, err)
	}
	if perm, err := c.GetPermission(context.Background(), "o", "r", "alice"); err != nil || perm != "write" {
		t.Fatalf("GetPermission alice = %q, %v", perm, err)
	}
	if perm, err := c.GetPermission(context.Background(), "o", "r", "mallory"); err != nil || perm != "none" {
		t.Fatalf("GetPermission mallory = %q, %v", perm, err)
	}
	_ = gotPath
}

func TestRealClientCreatePullRequestSequence(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var lastBlob, lastTree map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls" {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/blobs":
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			mu.Lock()
			lastBlob = m
			mu.Unlock()
			_, _ = io.WriteString(w, `{"sha":"blobsha1"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/trees":
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			mu.Lock()
			lastTree = m
			mu.Unlock()
			_, _ = io.WriteString(w, `{"sha":"treesha"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/commits":
			_, _ = io.WriteString(w, `{"sha":"commitsha"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/git/refs":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/aegisforge/issue-7-abc"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/pulls":
			_, _ = io.WriteString(w, `{"number":42,"html_url":"https://github.com/o/r/pull/42","head":{"sha":"commitsha"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/42/labels":
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL, StaticToken("tok"))
	res, err := c.CreatePullRequest(context.Background(), CreatePRRequest{
		Owner: "o", Repo: "r", BaseSHA: "basesha", BaseRef: "main", Branch: "aegisforge/issue-7-abc",
		CommitMessage: "msg", Title: "title", Body: "body",
		Files:  []FileChange{{Path: "calc/calc.go", Content: []byte("package calc\n")}, {Path: "old.go", Delete: true}},
		Labels: []string{"aegisforge"},
	})
	if err != nil {
		t.Fatalf("CreatePullRequest: %v", err)
	}
	if res.Number != 42 || res.HeadSHA != "commitsha" || res.URL == "" || res.AlreadyExisted {
		t.Errorf("PR result wrong: %+v", res)
	}
	want := []string{
		"GET /repos/o/r/pulls",
		"POST /repos/o/r/git/blobs",
		"POST /repos/o/r/git/trees",
		"POST /repos/o/r/git/commits",
		"POST /repos/o/r/git/refs",
		"POST /repos/o/r/pulls",
		"POST /repos/o/r/issues/42/labels",
	}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Errorf("unexpected call sequence:\n got: %v\nwant: %v", calls, want)
	}
	if lastBlob["encoding"] != "base64" {
		t.Errorf("blob should be base64 encoded: %v", lastBlob)
	}
	entries, _ := lastTree["tree"].([]any)
	if len(entries) != 2 || lastTree["base_tree"] != "basesha" {
		t.Fatalf("tree body wrong: %v", lastTree)
	}
	del, _ := entries[1].(map[string]any)
	if del["path"] != "old.go" || del["sha"] != nil {
		t.Errorf("deletion entry must use sha:null, got %v", del)
	}
	for _, call := range calls {
		if strings.Contains(call, "merge") {
			t.Fatalf("merge API was called: %s", call)
		}
	}
}

func TestCreatePullRequestIdempotent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls" {
			_, _ = io.WriteString(w, `[{"number":9,"html_url":"https://github.com/o/r/pull/9","head":{"sha":"existing"}}]`)
			return
		}
		t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, StaticToken("tok"))
	res, err := c.CreatePullRequest(context.Background(), CreatePRRequest{Owner: "o", Repo: "r", Branch: "b", BaseSHA: "s", BaseRef: "main"})
	if err != nil {
		t.Fatalf("idempotent call failed: %v", err)
	}
	if !res.AlreadyExisted || res.Number != 9 || res.HeadSHA != "existing" {
		t.Errorf("existing PR not reused: %+v", res)
	}
}

func TestFakeClientBasics(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aegisforge.yaml"), []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := NewFake([]FakeSpec{{FullName: "fixture/app", Dir: dir, DefaultBranch: "main"}}, "write")
	f.SetIssue("fixture/app", Issue{Number: 1, Title: "t", Body: "b"})
	iss, err := f.GetIssue(context.Background(), "fixture", "app", 1)
	if err != nil || iss.Title != "t" {
		t.Fatalf("GetIssue: %+v %v", iss, err)
	}
	if _, err := f.GetIssue(context.Background(), "fixture", "app", 2); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing issue should be ErrNotFound: %v", err)
	}
	if perm, _ := f.GetPermission(context.Background(), "fixture", "app", "anyone"); perm != "write" {
		t.Errorf("default perm = %q", perm)
	}
	f.SetPermission("fixture/app", "bob", "read")
	if perm, _ := f.GetPermission(context.Background(), "fixture", "app", "bob"); perm != "read" {
		t.Errorf("override perm = %q", perm)
	}
	tarball, err := f.DownloadTarball(context.Background(), "fixture", "app", "main")
	if err != nil || len(tarball) == 0 {
		t.Fatalf("DownloadTarball: %v (%d bytes)", err, len(tarball))
	}
	content, found, err := f.GetRepoContent(context.Background(), "fixture", "app", "aegisforge.yaml", "main")
	if err != nil || !found || string(content) != "version: 1\n" {
		t.Fatalf("fake content: %q %v %v", content, found, err)
	}
	req := CreatePRRequest{Owner: "fixture", Repo: "app", BaseRef: "main", BaseSHA: FakeBaseSHA, Branch: "aegisforge/issue-1-x", Title: "x", Body: "y", Files: []FileChange{{Path: "a.txt", Content: []byte("hi")}}}
	r1, err := f.CreatePullRequest(context.Background(), req)
	if err != nil || r1.Number == 0 || r1.HeadSHA == "" {
		t.Fatalf("fake PR: %+v %v", r1, err)
	}
	r2, err := f.CreatePullRequest(context.Background(), req)
	if err != nil || !r2.AlreadyExisted || r2.Number != r1.Number {
		t.Fatalf("fake PR should be idempotent: %+v %v", r2, err)
	}
	if len(f.PullRequests()) != 1 {
		t.Errorf("expected 1 PR, got %d", len(f.PullRequests()))
	}
	if err := f.CommentOnIssue(context.Background(), "fixture", "app", 1, "hello"); err != nil {
		t.Fatal(err)
	}
	if got := f.Comments("fixture/app", 1); len(got) != 1 || got[0] != "hello" {
		t.Errorf("comments wrong: %v", got)
	}
}
