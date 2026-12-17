package policy

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseManifestDefaultsAndMerge(t *testing.T) {
	raw := []byte(`
version: 1
commands:
  allow:
    - ["go", "test"]
  max_timeout_seconds: 90
test_commands:
  - ["go", "test", "./..."]
protected_paths:
  - "secrets/**"
limits:
  max_files: 5
  max_changed_lines: 100
  max_file_bytes: 1024
`)
	m, err := ParseManifest(raw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if m.Commands.MaxOutputBytes != 40_000 {
		t.Errorf("default max_output_bytes not applied: %d", m.Commands.MaxOutputBytes)
	}
	if !IsProtected("secrets/key.pem", m) {
		t.Error("custom protected path not honoured")
	}
	if !IsProtected(".github/workflows/ci.yml", m) || !IsProtected(ManifestFileName, m) {
		t.Error("platform-protected paths must always be present")
	}
	if len(m.AllowedPaths) == 0 || m.AllowedPaths[0] != "**" {
		t.Errorf("default allowed_paths missing: %v", m.AllowedPaths)
	}
}

func TestParseManifestRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"unknown field":        "version: 1\nbogus: true\n",
		"wrong version":        "version: 2\n",
		"test not allowed":     "version: 1\ncommands:\n  allow: []\ntest_commands:\n  - [\"go\", \"test\"]\nlimits:\n  max_files: 5\n  max_changed_lines: 10\n  max_file_bytes: 100\n",
		"banned binary":        "version: 1\ncommands:\n  allow:\n    - [\"bash\", \"-c\", \"ls\"]\nlimits:\n  max_files: 5\n  max_changed_lines: 10\n  max_file_bytes: 100\n",
		"limits too large":     "version: 1\nlimits:\n  max_files: 9999\n  max_changed_lines: 10\n  max_file_bytes: 100\n",
		"timeout out of range": "version: 1\ncommands:\n  max_timeout_seconds: 1000\nlimits:\n  max_files: 5\n  max_changed_lines: 10\n  max_file_bytes: 100\n",
	}
	for name, raw := range cases {
		if _, err := ParseManifest([]byte(raw)); !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("%s: expected ErrInvalidManifest, got %v", name, err)
		}
	}
}

func TestDefaultManifestAllowsNoCommands(t *testing.T) {
	m := DefaultManifest()
	if ok, _ := CommandAllowed([]string{"go", "test", "./..."}, m); ok {
		t.Fatal("default manifest must not allow any command")
	}
	if IsProtected("README.md", m) {
		t.Fatal("README.md should not be protected by default")
	}
}

func TestCleanRelPath(t *testing.T) {
	good := map[string]string{
		"a.go":           "a.go",
		"./a/b.go":       "a/b.go",
		"dir//x/../y.go": "dir/y.go",
	}
	for in, want := range good {
		got, err := CleanRelPath(in)
		if err != nil || got != want {
			t.Errorf("CleanRelPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{"", "/etc/passwd", "../x", "a/../../x", ".git/config", "a/.git/HEAD", "a\\b", "x\x00y"}
	for _, in := range bad {
		if _, err := CleanRelPath(in); err == nil {
			t.Errorf("CleanRelPath(%q) unexpectedly succeeded", in)
		}
	}
}

func TestCheckWritable(t *testing.T) {
	m := DefaultManifest()
	m.AllowedPaths = []string{"src/**"}
	if _, err := CheckWritable("src/app.go", m); err != nil {
		t.Errorf("allowed path denied: %v", err)
	}
	for _, p := range []string{".github/workflows/ci.yml", "aegisforge.yaml", "CODEOWNERS"} {
		if _, err := CheckWritable(p, m); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("%s: expected ErrProtectedPath, got %v", p, err)
		}
	}
	if _, err := CheckWritable("docs/readme.md", m); !errors.Is(err, ErrPathDenied) {
		t.Errorf("expected ErrPathDenied outside allowed_paths, got %v", err)
	}
	if _, err := CheckWritable("../escape.go", m); err == nil {
		t.Error("traversal must be denied")
	}
}

func TestCommandAllowed(t *testing.T) {
	m := DefaultManifest()
	m.Commands.Allow = [][]string{{"go", "test"}, {"go", "build"}, {"npm", "test"}}
	allowed := [][]string{
		{"go", "test", "./..."},
		{"go", "test", "-run", "TestX", "./pkg"},
		{"npm", "test"},
	}
	for _, argv := range allowed {
		if ok, reason := CommandAllowed(argv, m); !ok {
			t.Errorf("%v should be allowed: %s", argv, reason)
		}
	}
	denied := [][]string{
		{"go", "run", "main.go"},
		{"go", "testx"},
		{"bash", "-c", "go test"},
		{"sh"},
		{"/bin/sh", "-c", "id"},
		{"curl", "http://example.com"},
		{"git", "push"},
		{"rm", "-rf", "/"},
		{},
	}
	for _, argv := range denied {
		if ok, _ := CommandAllowed(argv, m); ok {
			t.Errorf("%v must be denied", argv)
		}
	}
	// A command longer than the limit is rejected.
	long := append([]string{"go", "test"}, make([]string, MaxArgvLen)...)
	for i := range long {
		if long[i] == "" {
			long[i] = "x"
		}
	}
	if ok, _ := CommandAllowed(long, m); ok {
		t.Error("overlong argv allowed")
	}
}

func TestComputeChangesAndEvaluate(t *testing.T) {
	base := map[string][]byte{
		"calc.go":      []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"),
		"old.go":       []byte("package calc\n"),
		"unchanged.go": []byte("package calc\n// same\n"),
	}
	current := map[string][]byte{
		"calc.go":      []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Multiply(a, b int) int { return a * b }\n"),
		"new_test.go":  []byte("package calc\nimport \"testing\"\nfunc TestMultiply(t *testing.T) {}\n"),
		"unchanged.go": []byte("package calc\n// same\n"),
	}
	changes := ComputeChanges(base, current)
	if len(changes) != 3 {
		t.Fatalf("expected 3 changes, got %d: %+v", len(changes), changes)
	}
	byPath := map[string]Change{}
	for _, c := range changes {
		byPath[c.Path] = c
	}
	if c := byPath["calc.go"]; c.Status != StatusModified || c.AddedLines != 2 || c.DeletedLines != 0 {
		t.Errorf("calc.go change wrong: %+v", c)
	}
	if c := byPath["new_test.go"]; c.Status != StatusAdded || c.AddedLines != 3 {
		t.Errorf("new_test.go change wrong: %+v", c)
	}
	if c := byPath["old.go"]; c.Status != StatusDeleted || c.DeletedLines != 1 {
		t.Errorf("old.go change wrong: %+v", c)
	}

	m := DefaultManifest()
	rep := Evaluate(m, changes)
	if !rep.Passed {
		t.Fatalf("expected pass, got violations %v", rep.Violations)
	}
	if rep.FilesChanged != 3 || rep.LinesChanged != 2+3+1 {
		t.Errorf("stats wrong: %+v", rep)
	}
}

func TestEvaluateRejectsViolations(t *testing.T) {
	m := DefaultManifest()
	m.Limits.MaxFiles = 1
	m.Limits.MaxChangedLines = 2
	m.Limits.MaxFileBytes = 16
	changes := []Change{
		{Path: ".github/workflows/ci.yml", Status: StatusModified, Content: []byte("x"), Size: 1, AddedLines: 1},
		{Path: "bin.dat", Status: StatusAdded, Content: []byte{0, 1, 2}, Size: 3, Binary: true, AddedLines: 1},
		{Path: "big.txt", Status: StatusAdded, Content: []byte(strings.Repeat("a\n", 40)), Size: 80, AddedLines: 40},
	}
	rep := Evaluate(m, changes)
	if rep.Passed {
		t.Fatal("expected violations")
	}
	joined := strings.Join(rep.Violations, "\n")
	for _, want := range []string{"protected path", "binary files", "max_file_bytes", "max_files", "max_changed_lines"} {
		if !strings.Contains(joined, want) {
			t.Errorf("violations missing %q:\n%s", want, joined)
		}
	}
	empty := Evaluate(m, nil)
	if empty.Passed || !strings.Contains(strings.Join(empty.Violations, ";"), "no changes") {
		t.Errorf("empty change set should fail: %+v", empty)
	}
}

func TestRedact(t *testing.T) {
	in := "token ghp_abcdefghijklmnopqrstuvwxyz0123456789 and sk-or-v1-0123456789abcdef0123456789abcdef and api_key=supersecretvalue123"
	out := Redact(in)
	if strings.Contains(out, "ghp_") || strings.Contains(out, "sk-or-v1-") || strings.Contains(out, "supersecretvalue123") {
		t.Errorf("secret leaked: %s", out)
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Errorf("expected redaction marker: %s", out)
	}
	if got := Truncate("hello world", 5); !strings.HasPrefix(got, "hello") || len(got) > 5 {
		t.Errorf("Truncate wrong: %q", got)
	}
}

func TestTokenManager(t *testing.T) {
	tm := NewTokenManager("test-secret")
	tok, nonce, exp, err := tm.Mint("run-1", "developer", time.Minute)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if !strings.HasPrefix(tok, TokenPrefix+".") || nonce == "" || !exp.After(time.Now()) {
		t.Fatalf("bad mint output: %q %q %v", tok, nonce, exp)
	}
	claims, err := tm.Verify(tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.RunID != "run-1" || claims.Role != "developer" || claims.Nonce != nonce {
		t.Errorf("claims wrong: %+v", claims)
	}
	// Tampering with the payload invalidates the signature.
	parts := strings.Split(tok, ".")
	if _, err := tm.Verify(parts[0] + "." + parts[1] + "." + strings.Repeat("A", len(parts[2]))); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("tampered token accepted: %v", err)
	}
	// Another secret cannot verify it.
	if _, err := NewTokenManager("other").Verify(tok); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("foreign token accepted: %v", err)
	}
	// Expired tokens are rejected.
	expired := NewTokenManager("test-secret")
	expired.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, err := expired.Verify(tok); !errors.Is(err, ErrTokenInvalid) {
		t.Errorf("expired token accepted: %v", err)
	}
}
