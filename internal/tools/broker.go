// Package tools is the Go-side tool broker. The Python agent runtime never
// touches the sandbox or the filesystem directly: every tool call is sent here
// with a capability token and is authorised, jailed, executed, capped and
// recorded by the control plane.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// Error codes returned to the agent runtime.
const (
	CodeToolDenied         = "tool_denied"
	CodeInvalidArguments   = "invalid_arguments"
	CodeNotFound           = "not_found"
	CodePathDenied         = "path_denied"
	CodeProtectedPath      = "protected_path"
	CodeCommandNotAllowed  = "command_not_allowed"
	CodeTooLarge           = "too_large"
	CodeSandboxUnavailable = "sandbox_unavailable"
	CodeInternal           = "internal"
)

// Tool names understood by the broker.
const (
	ToolListFiles   = "list_files"
	ToolReadFile    = "read_file"
	ToolSearchFiles = "search_files"
	ToolWriteFile   = "write_file"
	ToolDeleteFile  = "delete_file"
	ToolRunCommand  = "run_command"
)

const (
	maxReadBytes      = 40_000
	maxSearchMatches  = 80
	maxSearchFiles    = 3000
	maxSearchFileSize = 256 * 1024
	maxListEntries    = 400
	maxSnapshotBytes  = 200 << 20
)

// ToolError is the machine-readable error returned for a failed tool call.
type ToolError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Result is the broker's response for one tool call.
type Result struct {
	OK        bool       `json:"ok"`
	Output    string     `json:"output,omitempty"`
	ExitCode  *int       `json:"exit_code,omitempty"`
	Truncated bool       `json:"truncated,omitempty"`
	Error     *ToolError `json:"error,omitempty"`
}

// Call is one tool invocation request from the agent runtime.
type Call struct {
	RunID     uuid.UUID
	SandboxID string
	Role      string
	Manifest  policy.Manifest
	Tool      string
	Arguments json.RawMessage
}

// Broker executes tool calls against a sandbox.
type Broker struct {
	sbx     sandbox.Sandbox
	store   *store.Store
	metrics *metrics.Metrics
}

// NewBroker wires a Broker.
func NewBroker(sbx sandbox.Sandbox, st *store.Store, m *metrics.Metrics) *Broker {
	return &Broker{sbx: sbx, store: st, metrics: m}
}

// SnapshotMaxBytes is exported for the workflow engine's diff step.
const SnapshotMaxBytes = maxSnapshotBytes

var roleTools = map[string]map[string]bool{
	"architect": {ToolListFiles: true, ToolReadFile: true, ToolSearchFiles: true},
	"developer": {ToolListFiles: true, ToolReadFile: true, ToolSearchFiles: true, ToolWriteFile: true, ToolDeleteFile: true, ToolRunCommand: true},
	"qa":        {ToolListFiles: true, ToolReadFile: true, ToolSearchFiles: true, ToolRunCommand: true},
}

// Execute authorises, runs and records one tool call.
func (b *Broker) Execute(ctx context.Context, call Call) Result {
	start := time.Now()
	res, exitCode, outputBytes := b.execute(ctx, call)
	if b.metrics != nil {
		b.metrics.ToolCalls.Add(1)
		if !res.OK && res.Error != nil && !res.Error.Retryable {
			b.metrics.ToolDenied.Add(1)
		}
	}
	if b.store != nil {
		args := call.Arguments
		if len(args) == 0 {
			args = []byte("{}")
		}
		args = []byte(policy.Truncate(policy.Redact(string(args)), 8192))
		rec := store.ToolInvocationRecord{
			RunID: call.RunID, Role: call.Role, Tool: call.Tool, Arguments: args, OK: res.OK,
			ExitCode: exitCode, DurationMS: int(time.Since(start).Milliseconds()), OutputBytes: outputBytes,
		}
		if res.Error != nil {
			rec.ErrorCode = res.Error.Code
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = b.store.RecordToolInvocation(rctx, rec)
	}
	return res
}

func (b *Broker) execute(ctx context.Context, call Call) (Result, *int, int) {
	allowed, ok := roleTools[call.Role]
	if !ok {
		return deny(CodeToolDenied, "unknown agent role"), nil, 0
	}
	if !allowed[call.Tool] {
		return deny(CodeToolDenied, fmt.Sprintf("tool %q is not available to role %q", call.Tool, call.Role)), nil, 0
	}
	if call.SandboxID == "" {
		return infraErr(CodeSandboxUnavailable, "no sandbox is attached to this run"), nil, 0
	}
	args, err := decodeArgs(call.Arguments)
	if err != nil {
		return deny(CodeInvalidArguments, err.Error()), nil, 0
	}

	switch call.Tool {
	case ToolListFiles:
		return b.listFiles(ctx, call, args)
	case ToolReadFile:
		return b.readFile(ctx, call, args)
	case ToolSearchFiles:
		return b.searchFiles(ctx, call, args)
	case ToolWriteFile:
		return b.writeFile(ctx, call, args)
	case ToolDeleteFile:
		return b.deleteFile(ctx, call, args)
	case ToolRunCommand:
		return b.runCommand(ctx, call, args)
	default:
		return deny(CodeToolDenied, "unknown tool"), nil, 0
	}
}

func (b *Broker) listFiles(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	dir := "."
	if v, ok := args["path"]; ok {
		s, ok := v.(string)
		if !ok {
			return deny(CodeInvalidArguments, "path must be a string"), nil, 0
		}
		dir = s
	}
	cleanDir, err := policy.CleanDirPath(dir)
	if err != nil {
		return deny(CodePathDenied, err.Error()), nil, 0
	}
	depth := 3
	if v, ok := args["max_depth"]; ok {
		n, ok := asInt(v)
		if !ok {
			return deny(CodeInvalidArguments, "max_depth must be an integer"), nil, 0
		}
		depth = n
	}
	if depth < 1 {
		depth = 1
	}
	if depth > 6 {
		depth = 6
	}
	entries, err := b.sbx.List(ctx, call.SandboxID)
	if err != nil {
		return mapSandboxErr(err), nil, 0
	}
	var sb strings.Builder
	count := 0
	truncated := false
	for _, e := range entries {
		rel := e.Path
		if cleanDir != "." {
			prefix := cleanDir + "/"
			if !strings.HasPrefix(rel, prefix) {
				continue
			}
			rel = strings.TrimPrefix(rel, prefix)
		}
		if strings.Count(rel, "/")+1 > depth {
			continue
		}
		if count >= maxListEntries {
			truncated = true
			break
		}
		fmt.Fprintf(&sb, "%s (%d bytes)\n", e.Path, e.Size)
		count++
	}
	if count == 0 {
		sb.WriteString("(no files)\n")
	}
	if truncated {
		sb.WriteString("...[listing truncated]")
	}
	out := sb.String()
	return Result{OK: true, Output: out, Truncated: truncated}, nil, len(out)
}

func (b *Broker) readFile(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	pathArg, ok := args["path"].(string)
	if !ok || pathArg == "" {
		return deny(CodeInvalidArguments, "path is required and must be a string"), nil, 0
	}
	clean, err := policy.CleanRelPath(pathArg)
	if err != nil {
		return deny(CodePathDenied, err.Error()), nil, 0
	}
	startLine, endLine := 0, 0
	if v, ok := args["start_line"]; ok {
		n, ok := asInt(v)
		if !ok || n < 1 {
			return deny(CodeInvalidArguments, "start_line must be a positive integer"), nil, 0
		}
		startLine = n
	}
	if v, ok := args["end_line"]; ok {
		n, ok := asInt(v)
		if !ok || n < 1 {
			return deny(CodeInvalidArguments, "end_line must be a positive integer"), nil, 0
		}
		endLine = n
	}
	data, err := b.sbx.GetFile(ctx, call.SandboxID, clean)
	if err != nil {
		if errors.Is(err, sandbox.ErrNotFound) {
			return deny(CodeNotFound, fmt.Sprintf("file not found: %s", clean)), nil, 0
		}
		return mapSandboxErr(err), nil, 0
	}
	lines := splitLines(string(data))
	if startLine == 0 {
		startLine = 1
	}
	if endLine == 0 || endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > len(lines) {
		return Result{OK: true, Output: fmt.Sprintf("(file has %d lines)", len(lines))}, nil, 0
	}
	var sb strings.Builder
	for i := startLine; i <= endLine; i++ {
		fmt.Fprintf(&sb, "%6d| %s\n", i, lines[i-1])
	}
	out := sb.String()
	if len(out) > maxReadBytes {
		out = policy.Truncate(out, maxReadBytes)
		return Result{OK: true, Output: out, Truncated: true}, nil, len(out)
	}
	return Result{OK: true, Output: out}, nil, len(out)
}

func (b *Broker) searchFiles(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	query, ok := args["query"].(string)
	if !ok || query == "" {
		return deny(CodeInvalidArguments, "query is required and must be a non-empty string"), nil, 0
	}
	if len(query) > 200 {
		return deny(CodeInvalidArguments, "query is longer than 200 bytes"), nil, 0
	}
	re, err := regexp.Compile(query)
	if err != nil {
		return deny(CodeInvalidArguments, "query is not a valid Go regular expression: "+err.Error()), nil, 0
	}
	dir := "."
	if v, ok := args["path"]; ok {
		s, ok := v.(string)
		if !ok {
			return deny(CodeInvalidArguments, "path must be a string"), nil, 0
		}
		dir = s
	}
	cleanDir, err := policy.CleanDirPath(dir)
	if err != nil {
		return deny(CodePathDenied, err.Error()), nil, 0
	}
	entries, err := b.sbx.List(ctx, call.SandboxID)
	if err != nil {
		return mapSandboxErr(err), nil, 0
	}
	var sb strings.Builder
	matches := 0
	scanned := 0
	for _, e := range entries {
		if cleanDir != "." && e.Path != cleanDir && !strings.HasPrefix(e.Path, cleanDir+"/") {
			continue
		}
		if e.Size > maxSearchFileSize {
			continue
		}
		if scanned >= maxSearchFiles {
			break
		}
		scanned++
		data, err := b.sbx.GetFile(ctx, call.SandboxID, e.Path)
		if err != nil {
			continue
		}
		if isBinary(data) {
			continue
		}
		for i, line := range splitLines(string(data)) {
			if !re.MatchString(line) {
				continue
			}
			trimmed := strings.TrimSpace(line)
			if len(trimmed) > 300 {
				trimmed = trimmed[:300] + "…"
			}
			fmt.Fprintf(&sb, "%s:%d: %s\n", e.Path, i+1, trimmed)
			matches++
			if matches >= maxSearchMatches {
				break
			}
		}
		if matches >= maxSearchMatches {
			sb.WriteString("...[search truncated]\n")
			break
		}
	}
	out := sb.String()
	if matches == 0 {
		out = "No matches."
	}
	if len(out) > maxReadBytes {
		out = policy.Truncate(out, maxReadBytes)
	}
	return Result{OK: true, Output: out, Truncated: matches >= maxSearchMatches}, nil, len(out)
}

func (b *Broker) writeFile(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	pathArg, ok := args["path"].(string)
	if !ok || pathArg == "" {
		return deny(CodeInvalidArguments, "path is required and must be a string"), nil, 0
	}
	content, ok := args["content"].(string)
	if !ok {
		return deny(CodeInvalidArguments, "content is required and must be a string"), nil, 0
	}
	clean, err := policy.CheckWritable(pathArg, call.Manifest)
	if err != nil {
		return denyPathErr(err), nil, 0
	}
	limit := call.Manifest.Limits.MaxFileBytes
	if limit <= 0 {
		limit = 512 * 1024
	}
	if len(content) > limit {
		return deny(CodeTooLarge, fmt.Sprintf("content is %d bytes; max_file_bytes is %d", len(content), limit)), nil, 0
	}
	if err := b.sbx.PutFile(ctx, call.SandboxID, clean, []byte(content)); err != nil {
		return mapSandboxErr(err), nil, 0
	}
	out := fmt.Sprintf("Wrote %d bytes to %s", len(content), clean)
	return Result{OK: true, Output: out}, nil, len(out)
}

func (b *Broker) deleteFile(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	pathArg, ok := args["path"].(string)
	if !ok || pathArg == "" {
		return deny(CodeInvalidArguments, "path is required and must be a string"), nil, 0
	}
	clean, err := policy.CheckWritable(pathArg, call.Manifest)
	if err != nil {
		return denyPathErr(err), nil, 0
	}
	if err := b.sbx.DeleteFile(ctx, call.SandboxID, clean); err != nil {
		return mapSandboxErr(err), nil, 0
	}
	out := fmt.Sprintf("Deleted %s", clean)
	return Result{OK: true, Output: out}, nil, len(out)
}

func (b *Broker) runCommand(ctx context.Context, call Call, args map[string]any) (Result, *int, int) {
	rawArgv, ok := args["argv"].([]any)
	if !ok {
		// Accept a []string produced by in-process callers.
		if ss, ok2 := args["argv"].([]string); ok2 {
			rawArgv = make([]any, len(ss))
			for i, s := range ss {
				rawArgv[i] = s
			}
		} else {
			return deny(CodeInvalidArguments, "argv is required and must be an array of strings"), nil, 0
		}
	}
	argv := make([]string, 0, len(rawArgv))
	for _, v := range rawArgv {
		s, ok := v.(string)
		if !ok {
			return deny(CodeInvalidArguments, "argv entries must be strings"), nil, 0
		}
		argv = append(argv, s)
	}
	if allowed, reason := policy.CommandAllowed(argv, call.Manifest); !allowed {
		return deny(CodeCommandNotAllowed, reason), nil, 0
	}
	maxTimeout := call.Manifest.Commands.MaxTimeoutSeconds
	if maxTimeout <= 0 {
		maxTimeout = 60
	}
	timeout := maxTimeout
	if timeout > 120 {
		timeout = 120
	}
	if v, ok := args["timeout_seconds"]; ok {
		n, ok := asInt(v)
		if !ok || n < 1 {
			return deny(CodeInvalidArguments, "timeout_seconds must be a positive integer"), nil, 0
		}
		timeout = n
	}
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	maxOutput := call.Manifest.Commands.MaxOutputBytes
	if maxOutput <= 0 {
		maxOutput = 40_000
	}
	if maxOutput > policy.MaxManifestOutputBytes {
		maxOutput = policy.MaxManifestOutputBytes
	}
	res, err := b.sbx.Exec(ctx, call.SandboxID, argv, time.Duration(timeout)*time.Second, maxOutput)
	if err != nil {
		if errors.Is(err, sandbox.ErrNotFound) {
			return infraErr(CodeSandboxUnavailable, "sandbox is no longer available"), nil, 0
		}
		return infraErr(CodeSandboxUnavailable, "sandbox execution failed"), nil, 0
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "exit_code: %d\n", res.ExitCode)
	sb.Write(res.Output)
	if res.Truncated {
		sb.WriteString("\n...[output truncated]")
	}
	out := sb.String()
	exit := res.ExitCode
	return Result{OK: true, Output: out, ExitCode: &exit, Truncated: res.Truncated}, &exit, len(out)
}

func decodeArgs(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	if m == nil {
		return nil, fmt.Errorf("arguments must be a JSON object")
	}
	return m, nil
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	default:
		return 0, false
	}
}

func splitLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return []string{""}
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func isBinary(b []byte) bool {
	n := len(b)
	if n > 8000 {
		n = 8000
	}
	return bytes.IndexByte(b[:n], 0) >= 0
}

func deny(code, msg string) Result {
	return Result{OK: false, Error: &ToolError{Code: code, Message: msg, Retryable: false}}
}

func infraErr(code, msg string) Result {
	return Result{OK: false, Error: &ToolError{Code: code, Message: msg, Retryable: true}}
}

func denyPathErr(err error) Result {
	switch {
	case errors.Is(err, policy.ErrProtectedPath):
		return deny(CodeProtectedPath, err.Error())
	case errors.Is(err, policy.ErrPathDenied), errors.Is(err, policy.ErrInvalidPath):
		return deny(CodePathDenied, err.Error())
	default:
		return deny(CodeInvalidArguments, err.Error())
	}
}

func mapSandboxErr(err error) Result {
	if errors.Is(err, sandbox.ErrNotFound) {
		return infraErr(CodeSandboxUnavailable, "sandbox is no longer available")
	}
	return infraErr(CodeSandboxUnavailable, "sandbox operation failed")
}

// ParseExitCode extracts the numeric exit code from an exec result's first line.
func ParseExitCode(output string) (int, bool) {
	line, _, _ := strings.Cut(output, "\n")
	line = strings.TrimPrefix(line, "exit_code: ")
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		return 0, false
	}
	return n, true
}
