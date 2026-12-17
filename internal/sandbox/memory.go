package sandbox

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// MemorySandbox is an in-process Sandbox used by tests. It never executes a
// real command unless ExecHook is supplied, so unit tests stay hermetic.
type MemorySandbox struct {
	mu        sync.Mutex
	files     map[string]map[string][]byte
	alive     map[string]bool
	nextID    int
	ExecHook  func(id string, argv []string) (ExecResult, error)
	Destroyed []string
}

// NewMemorySandbox creates an empty MemorySandbox.
func NewMemorySandbox() *MemorySandbox {
	return &MemorySandbox{files: map[string]map[string][]byte{}, alive: map[string]bool{}}
}

// Create allocates an in-memory sandbox id.
func (m *MemorySandbox) Create(_ context.Context, spec Spec) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := fmt.Sprintf("mem-%d", m.nextID)
	if spec.ID != "" {
		id = spec.ID
	}
	m.files[id] = map[string][]byte{}
	m.alive[id] = true
	return id, nil
}

// Seed populates the workspace.
func (m *MemorySandbox) Seed(ctx context.Context, id string, files map[string][]byte) error {
	for p, c := range files {
		if err := m.PutFile(ctx, id, p, c); err != nil {
			return err
		}
	}
	return nil
}

// Alive reports whether id exists.
func (m *MemorySandbox) Alive(_ context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.alive[id], nil
}

// Destroy forgets the sandbox.
func (m *MemorySandbox) Destroy(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.alive[id] = false
	delete(m.files, id)
	m.Destroyed = append(m.Destroyed, id)
	return nil
}

// Exec delegates to ExecHook when set; otherwise the command "succeeds" silently.
func (m *MemorySandbox) Exec(_ context.Context, id string, argv []string, _ time.Duration, maxOutputBytes int) (ExecResult, error) {
	m.mu.Lock()
	alive := m.alive[id]
	hook := m.ExecHook
	m.mu.Unlock()
	if !alive {
		return ExecResult{}, ErrNotRunning
	}
	if hook == nil {
		return ExecResult{ExitCode: 0, Output: []byte("ok\n")}, nil
	}
	res, err := hook(id, argv)
	if maxOutputBytes > 0 && len(res.Output) > maxOutputBytes {
		res.Output = res.Output[:maxOutputBytes]
		res.Truncated = true
	}
	return res, err
}

// PutFile writes a file.
func (m *MemorySandbox) PutFile(_ context.Context, id, relPath string, content []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive[id] {
		return ErrNotRunning
	}
	cp := make([]byte, len(content))
	copy(cp, content)
	m.files[id][relPath] = cp
	return nil
}

// GetFile reads a file.
func (m *MemorySandbox) GetFile(_ context.Context, id, relPath string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive[id] {
		return nil, ErrNotRunning
	}
	data, ok := m.files[id][relPath]
	if !ok {
		return nil, ErrNotFound
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	return cp, nil
}

// DeleteFile removes a file.
func (m *MemorySandbox) DeleteFile(_ context.Context, id, relPath string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive[id] {
		return ErrNotRunning
	}
	delete(m.files[id], relPath)
	return nil
}

// List returns all files sorted by path.
func (m *MemorySandbox) List(_ context.Context, id string) ([]FileEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive[id] {
		return nil, ErrNotRunning
	}
	out := make([]FileEntry, 0, len(m.files[id]))
	for p, c := range m.files[id] {
		out = append(out, FileEntry{Path: p, Size: int64(len(c))})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// Snapshot returns a copy of all workspace files.
func (m *MemorySandbox) Snapshot(_ context.Context, id string, maxTotalBytes int64) (map[string][]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.alive[id] {
		return nil, ErrNotRunning
	}
	out := map[string][]byte{}
	var total int64
	for p, c := range m.files[id] {
		total += int64(len(c))
		if maxTotalBytes > 0 && total > maxTotalBytes {
			return nil, ErrTooLarge
		}
		cp := make([]byte, len(c))
		copy(cp, c)
		out[p] = cp
	}
	return out, nil
}
