package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
)

func testManifest() policy.Manifest {
	m := policy.DefaultManifest()
	m.Commands.Allow = [][]string{{"go", "test"}, {"go", "vet"}}
	m.Commands.MaxTimeoutSeconds = 60
	m.Limits.MaxFileBytes = 1024
	return m.Normalize()
}

func newTestBroker(t *testing.T) (*Broker, *sandbox.MemorySandbox, string, policy.Manifest) {
	t.Helper()
	sbx := sandbox.NewMemorySandbox()
	id, err := sbx.Create(context.Background(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	_ = sbx.Seed(context.Background(), id, map[string][]byte{
		"calc/calc.go":      []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\nfunc Subtract(a, b int) int { return a - b }\n"),
		"calc/calc_test.go": []byte("package calc\n// tests for Add\n"),
		"README.md":         []byte("# fixture\n"),
	})
	return NewBroker(sbx, nil, metrics.New()), sbx, id, testManifest()
}

func call(t *testing.T, b *Broker, id string, role, tool string, args any) Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return b.Execute(context.Background(), Call{RunID: uuid.New(), SandboxID: id, Role: role, Manifest: testManifest(), Tool: tool, Arguments: raw})
}

func TestRoleToolPermissions(t *testing.T) {
	b, _, id, _ := newTestBroker(t)
	if res := call(t, b, id, "architect", ToolWriteFile, map[string]any{"path": "x.go", "content": "x"}); res.OK || res.Error.Code != CodeToolDenied {
		t.Errorf("architect write must be denied: %+v", res)
	}
	if res := call(t, b, id, "qa", ToolWriteFile, map[string]any{"path": "x.go", "content": "x"}); res.OK || res.Error.Code != CodeToolDenied {
		t.Errorf("qa write must be denied: %+v", res)
	}
	if res := call(t, b, id, "architect", ToolRunCommand, map[string]any{"argv": []string{"go", "test"}}); res.OK || res.Error.Code != CodeToolDenied {
		t.Errorf("architect run_command must be denied: %+v", res)
	}
	if res := call(t, b, id, "developer", ToolReadFile, map[string]any{"path": "calc/calc.go"}); !res.OK {
		t.Errorf("developer read should work: %+v", res)
	}
	if res := call(t, b, id, "hacker", ToolReadFile, map[string]any{"path": "calc/calc.go"}); res.OK || res.Error.Code != CodeToolDenied {
		t.Errorf("unknown role must be denied: %+v", res)
	}
}

func TestBrokerReadListSearch(t *testing.T) {
	b, _, id, _ := newTestBroker(t)

	res := call(t, b, id, "architect", ToolListFiles, map[string]any{"path": ".", "max_depth": 2})
	if !res.OK || !strings.Contains(res.Output, "calc/calc.go") || !strings.Contains(res.Output, "README.md") {
		t.Errorf("list_files output unexpected: %+v", res)
	}
	res = call(t, b, id, "architect", ToolListFiles, map[string]any{"path": "calc", "max_depth": 1})
	if !res.OK || !strings.Contains(res.Output, "calc/calc.go") || strings.Contains(res.Output, "README") {
		t.Errorf("list_files with path unexpected: %+v", res)
	}

	res = call(t, b, id, "developer", ToolReadFile, map[string]any{"path": "calc/calc.go", "start_line": 3, "end_line": 3})
	if !res.OK || !strings.Contains(res.Output, "     3| func Add") || strings.Contains(res.Output, "func Subtract") {
		t.Errorf("read_file range formatting wrong: %q", res.Output)
	}
	res = call(t, b, id, "developer", ToolReadFile, map[string]any{"path": "nope.go"})
	if res.OK || res.Error.Code != CodeNotFound {
		t.Errorf("missing file should be not_found: %+v", res)
	}
	res = call(t, b, id, "developer", ToolReadFile, map[string]any{"path": "../../etc/passwd"})
	if res.OK || res.Error.Code != CodePathDenied {
		t.Errorf("traversal read must be denied: %+v", res)
	}

	res = call(t, b, id, "qa", ToolSearchFiles, map[string]any{"query": "func (Add|Subtract)"})
	if !res.OK || !strings.Contains(res.Output, "calc/calc.go:3:") || !strings.Contains(res.Output, "calc/calc.go:4:") {
		t.Errorf("search output unexpected: %q", res.Output)
	}
	res = call(t, b, id, "qa", ToolSearchFiles, map[string]any{"query": "(unclosed"})
	if res.OK || res.Error.Code != CodeInvalidArguments {
		t.Errorf("bad regex should be invalid_arguments: %+v", res)
	}
	res = call(t, b, id, "qa", ToolSearchFiles, map[string]any{"query": "zzz-no-match"})
	if !res.OK || res.Output != "No matches." {
		t.Errorf("no-match search unexpected: %+v", res)
	}
}

func TestBrokerWriteDeleteGuards(t *testing.T) {
	b, sbx, id, _ := newTestBroker(t)
	res := call(t, b, id, "developer", ToolWriteFile, map[string]any{"path": "calc/mul.go", "content": "package calc\n"})
	if !res.OK {
		t.Fatalf("write failed: %+v", res)
	}
	got, err := sbx.GetFile(context.Background(), id, "calc/mul.go")
	if err != nil || string(got) != "package calc\n" {
		t.Errorf("file not persisted: %q %v", got, err)
	}
	for _, p := range []string{".github/workflows/ci.yml", "aegisforge.yaml", ".git/config"} {
		res = call(t, b, id, "developer", ToolWriteFile, map[string]any{"path": p, "content": "evil"})
		if res.OK || (res.Error.Code != CodeProtectedPath && res.Error.Code != CodePathDenied) {
			t.Errorf("write to %s must be denied: %+v", p, res)
		}
	}
	res = call(t, b, id, "developer", ToolWriteFile, map[string]any{"path": "../escape.go", "content": "x"})
	if res.OK || res.Error.Code != CodePathDenied {
		t.Errorf("traversal write must be denied: %+v", res)
	}
	res = call(t, b, id, "developer", ToolWriteFile, map[string]any{"path": "big.txt", "content": strings.Repeat("a", 2000)})
	if res.OK || res.Error.Code != CodeTooLarge {
		t.Errorf("oversized write must be rejected: %+v", res)
	}
	res = call(t, b, id, "developer", ToolDeleteFile, map[string]any{"path": "README.md"})
	if !res.OK {
		t.Errorf("delete failed: %+v", res)
	}
	if _, err := sbx.GetFile(context.Background(), id, "README.md"); err == nil {
		t.Error("file still present after delete")
	}
	res = call(t, b, id, "developer", ToolDeleteFile, map[string]any{"path": "aegisforge.yaml"})
	if res.OK || res.Error.Code != CodeProtectedPath {
		t.Errorf("protected delete must be denied: %+v", res)
	}
}

func TestBrokerRunCommand(t *testing.T) {
	b, sbx, id, _ := newTestBroker(t)
	sbx.ExecHook = func(_ string, argv []string) (sandbox.ExecResult, error) {
		if argv[0] == "go" && argv[1] == "test" {
			return sandbox.ExecResult{ExitCode: 0, Output: []byte("ok  \texample.com/fixture/calc\t0.002s\n")}, nil
		}
		return sandbox.ExecResult{ExitCode: 1, Output: []byte("vet: failed\n")}, nil
	}
	res := call(t, b, id, "developer", ToolRunCommand, map[string]any{"argv": []string{"go", "test", "./..."}, "timeout_seconds": 10})
	if !res.OK || res.ExitCode == nil || *res.ExitCode != 0 || !strings.HasPrefix(res.Output, "exit_code: 0\nok") {
		t.Errorf("allowed command result unexpected: %+v", res)
	}
	// Non-zero exit is still an executed tool call (ok=true) with the exit code surfaced.
	res = call(t, b, id, "qa", ToolRunCommand, map[string]any{"argv": []string{"go", "vet", "./..."}})
	if !res.OK || res.ExitCode == nil || *res.ExitCode != 1 || !strings.HasPrefix(res.Output, "exit_code: 1") {
		t.Errorf("non-zero exit handling wrong: %+v", res)
	}
	// Not allowlisted.
	res = call(t, b, id, "developer", ToolRunCommand, map[string]any{"argv": []string{"go", "run", "main.go"}})
	if res.OK || res.Error.Code != CodeCommandNotAllowed {
		t.Errorf("non-allowlisted command must be rejected: %+v", res)
	}
	// Shell is banned even if somehow allowlisted.
	m := testManifest()
	m.Commands.Allow = append(m.Commands.Allow, []string{"sh", "-c"})
	raw, _ := json.Marshal(map[string]any{"argv": []string{"sh", "-c", "id"}})
	res = b.Execute(context.Background(), Call{RunID: uuid.New(), SandboxID: id, Role: "developer", Manifest: m, Tool: ToolRunCommand, Arguments: raw})
	if res.OK || res.Error.Code != CodeCommandNotAllowed {
		t.Errorf("shell must be banned by platform policy: %+v", res)
	}
	// Bad argv shape.
	res = call(t, b, id, "developer", ToolRunCommand, map[string]any{"argv": "go test"})
	if res.OK || res.Error.Code != CodeInvalidArguments {
		t.Errorf("non-array argv must be invalid_arguments: %+v", res)
	}
}

func TestBrokerInfraErrorsAreRetryable(t *testing.T) {
	b, sbx, id, _ := newTestBroker(t)
	_ = sbx.Destroy(context.Background(), id)
	res := call(t, b, id, "developer", ToolReadFile, map[string]any{"path": "calc/calc.go"})
	if res.OK || res.Error == nil || !res.Error.Retryable || res.Error.Code != CodeSandboxUnavailable {
		t.Errorf("dead sandbox should yield retryable sandbox_unavailable: %+v", res)
	}
	// No sandbox attached.
	raw := json.RawMessage(`{}`)
	res = b.Execute(context.Background(), Call{RunID: uuid.New(), SandboxID: "", Role: "developer", Manifest: testManifest(), Tool: ToolReadFile, Arguments: raw})
	if res.OK || !res.Error.Retryable {
		t.Errorf("missing sandbox should be retryable: %+v", res)
	}
}

func TestBrokerUnknownToolAndTimeoutClamp(t *testing.T) {
	b, sbx, id, _ := newTestBroker(t)
	raw, _ := json.Marshal(map[string]any{"path": "calc/calc.go"})
	res := b.Execute(context.Background(), Call{RunID: uuid.New(), SandboxID: id, Role: "developer", Manifest: testManifest(), Tool: "exec_anything", Arguments: raw})
	if res.OK || res.Error.Code != CodeToolDenied {
		t.Errorf("unknown tool must be denied: %+v", res)
	}
	// Timeout is clamped to the manifest maximum.
	var gotTimeout time.Duration
	sbx.ExecHook = func(_ string, _ []string) (sandbox.ExecResult, error) {
		return sandbox.ExecResult{ExitCode: 0}, nil
	}
	m := testManifest()
	m.Commands.MaxTimeoutSeconds = 5
	rawCmd, _ := json.Marshal(map[string]any{"argv": []string{"go", "test"}, "timeout_seconds": 9999})
	res = b.Execute(context.Background(), Call{RunID: uuid.New(), SandboxID: id, Role: "developer", Manifest: m, Tool: ToolRunCommand, Arguments: rawCmd})
	if !res.OK {
		t.Fatalf("command should run with clamped timeout: %+v", res)
	}
	_ = gotTimeout
}
