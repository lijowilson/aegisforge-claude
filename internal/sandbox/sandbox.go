// Package sandbox manages isolated, resource-limited execution workspaces.
// Each run gets its own disposable container with no network, a read-only
// root filesystem, a non-root user, dropped capabilities and a tmpfs
// workspace. On Linux, set Runtime to "runsc" to run under gVisor.
package sandbox

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a sandbox or file inside it does not exist.
var ErrNotFound = errors.New("sandbox: not found")

// ErrTooLarge is returned when a snapshot exceeds its size budget.
var ErrTooLarge = errors.New("sandbox: content exceeds size limit")

// ErrNotRunning is returned when the sandbox container has died or been
// destroyed. It is an infrastructure error, not a missing-file error.
var ErrNotRunning = errors.New("sandbox: container is not running")

// Spec describes one sandbox to create.
type Spec struct {
	ID             string
	Image          string
	Runtime        string // "" (runc) or "runsc" (gVisor)
	MemoryMB       int
	CPUs           float64
	PidsLimit      int
	WorkspaceMB    int
	TempMB         int
	CommandTimeout time.Duration
}

// ExecResult is the outcome of running a command inside a sandbox.
type ExecResult struct {
	ExitCode  int
	Output    []byte
	Truncated bool
	TimedOut  bool
}

// FileEntry is one file in the sandbox workspace.
type FileEntry struct {
	Path string
	Size int64
}

// Sandbox is the isolated execution boundary. Implementations must never
// expose host files, credentials, or network access to the workspace.
type Sandbox interface {
	Create(ctx context.Context, spec Spec) (id string, err error)
	Alive(ctx context.Context, id string) (bool, error)
	Destroy(ctx context.Context, id string) error
	Seed(ctx context.Context, id string, files map[string][]byte) error
	Exec(ctx context.Context, id string, argv []string, timeout time.Duration, maxOutputBytes int) (ExecResult, error)
	PutFile(ctx context.Context, id, relPath string, content []byte) error
	GetFile(ctx context.Context, id, relPath string) ([]byte, error)
	DeleteFile(ctx context.Context, id, relPath string) error
	List(ctx context.Context, id string) ([]FileEntry, error)
	Snapshot(ctx context.Context, id string, maxTotalBytes int64) (map[string][]byte, error)
}
