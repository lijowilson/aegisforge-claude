package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	containerPrefix = "aegis-sbx-"
	workspaceRoot   = "/workspace"
	workspaceDir    = "/workspace/repo"
)

// DockerSandbox runs each workspace in a hardened Docker container.
//
// Hardening flags: --network none, --read-only rootfs, --cap-drop ALL,
// --security-opt no-new-privileges, non-root user 1000, no-new-privileges,
// pids/memory/cpu limits, tmpfs-only writable mounts. No host paths are bind
// mounted, so the workspace cannot see the host filesystem or the Docker
// socket. When Spec.Runtime is "runsc" the container runs under gVisor.
type DockerSandbox struct {
	Bin string // docker binary, defaults to "docker"
}

// NewDockerSandbox returns a Docker-backed sandbox manager.
func NewDockerSandbox() *DockerSandbox { return &DockerSandbox{Bin: "docker"} }

func (d *DockerSandbox) bin() string {
	if d.Bin == "" {
		return "docker"
	}
	return d.Bin
}

func containerName(id string) string { return containerPrefix + id }

func (d *DockerSandbox) run(ctx context.Context, stdin io.Reader, args ...string) (stdout, stderr []byte, exitCode int, err error) {
	cmd := exec.CommandContext(ctx, d.bin(), args...)
	cmd.Stdin = stdin
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return outBuf.Bytes(), errBuf.Bytes(), ee.ExitCode(), nil
		}
		return outBuf.Bytes(), errBuf.Bytes(), -1, err
	}
	return outBuf.Bytes(), errBuf.Bytes(), 0, nil
}

// Create hardens and starts a fresh container for spec.ID.
func (d *DockerSandbox) Create(ctx context.Context, spec Spec) (string, error) {
	if spec.Image == "" {
		return "", errors.New("sandbox: image is required")
	}
	memMB := spec.MemoryMB
	if memMB <= 0 {
		memMB = 2048
	}
	cpus := spec.CPUs
	if cpus <= 0 {
		cpus = 2
	}
	pids := spec.PidsLimit
	if pids <= 0 {
		pids = 256
	}
	workMB := spec.WorkspaceMB
	if workMB <= 0 {
		workMB = 512
	}
	tmpMB := spec.TempMB
	if tmpMB <= 0 {
		tmpMB = 512
	}
	name := containerName(spec.ID)
	args := []string{"create", "--name", name}
	if spec.Runtime != "" {
		args = append(args, "--runtime="+spec.Runtime)
	}
	args = append(args,
		"--network=none",
		"--read-only",
		"--user=1000:1000",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		"--pids-limit="+strconv.Itoa(pids),
		"--memory="+strconv.Itoa(memMB)+"m",
		"--memory-swap="+strconv.Itoa(memMB)+"m",
		"--cpus="+strconv.FormatFloat(cpus, 'f', -1, 64),
		"--ulimit=nofile=1024:1024",
		"--tmpfs", fmt.Sprintf("/tmp:rw,exec,nosuid,nodev,size=%dm,mode=1777", tmpMB),
		"--tmpfs", fmt.Sprintf("/workspace:rw,exec,nosuid,nodev,size=%dm,mode=1777", workMB),
		"-e", "HOME=/tmp",
		"-e", "TMPDIR=/tmp",
		"-e", "GOCACHE=/tmp/go-build",
		"-e", "GOMODCACHE=/tmp/go-mod",
		"-e", "GOPROXY=off",
		"-e", "GOTOOLCHAIN=local",
		"-e", "CI=true",
		"-e", "AEGIS_SANDBOX=1",
		"-w", workspaceRoot,
		spec.Image,
		"sleep", "infinity",
	)
	_, stderr, code, err := d.run(ctx, nil, args...)
	if err != nil {
		return "", fmt.Errorf("sandbox create: %w", err)
	}
	if code != 0 {
		// A stale container with the same name (e.g. after a crash) is not
		// reusable because we cannot vouch for its state; remove and retry once.
		if strings.Contains(string(stderr), "already in use") || strings.Contains(string(stderr), "Conflict") {
			_ = d.Destroy(ctx, spec.ID)
			_, stderr, code, err = d.run(ctx, nil, args...)
			if err != nil {
				return "", fmt.Errorf("sandbox create: %w", err)
			}
		}
		if code != 0 {
			return "", fmt.Errorf("sandbox create: exit %d: %s", code, strings.TrimSpace(string(stderr)))
		}
	}
	_, stderr, code, err = d.run(ctx, nil, "start", name)
	if err != nil {
		return "", fmt.Errorf("sandbox start: %w", err)
	}
	if code != 0 {
		_ = d.Destroy(ctx, spec.ID)
		return "", fmt.Errorf("sandbox start: exit %d: %s", code, strings.TrimSpace(string(stderr)))
	}
	return spec.ID, nil
}

// Alive reports whether the container is running.
func (d *DockerSandbox) Alive(ctx context.Context, id string) (bool, error) {
	stdout, _, code, err := d.run(ctx, nil, "inspect", "-f", "{{.State.Running}}", containerName(id))
	if err != nil {
		return false, err
	}
	if code != 0 {
		return false, nil
	}
	return strings.TrimSpace(string(stdout)) == "true", nil
}

// Destroy force-removes the container.
func (d *DockerSandbox) Destroy(ctx context.Context, id string) error {
	_, _, code, err := d.run(ctx, nil, "rm", "-f", containerName(id))
	if err != nil {
		return err
	}
	if code != 0 {
		return nil // already gone
	}
	return nil
}

// Seed extracts files into the workspace with a tar stream.
func (d *DockerSandbox) Seed(ctx context.Context, id string, files map[string][]byte) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := map[string]bool{}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sortStrings(names)
	for _, p := range names {
		parts := strings.Split(p, "/")
		for i := 1; i < len(parts); i++ {
			dir := strings.Join(parts[:i], "/")
			if dirs[dir] {
				continue
			}
			dirs[dir] = true
			if err := tw.WriteHeader(&tar.Header{Name: dir + "/", Mode: 0o755, Typeflag: tar.TypeDir}); err != nil {
				return err
			}
		}
		data := files[p]
		if err := tw.WriteHeader(&tar.Header{Name: p, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	// The workspace tmpfs is mounted fresh at container start with mode 1777;
	// create the repo directory as uid 1000 so seeded files are user-writable.
	_, stderr, code, err := d.run(ctx, &buf, "exec", "-i", containerName(id),
		"sh", "-c", "mkdir -p -- \"$1\" && tar -xf - -C \"$1\"", "_", workspaceDir)
	if err != nil {
		return fmt.Errorf("sandbox seed: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("sandbox seed: exit %d: %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.max > 0 && l.buf.Len() >= l.max {
		if len(p) > 0 {
			l.truncated = true
		}
		return len(p), nil
	}
	room := l.max - l.buf.Len()
	if l.max <= 0 || len(p) <= room {
		l.buf.Write(p)
		return len(p), nil
	}
	l.buf.Write(p[:room])
	l.truncated = true
	return len(p), nil
}

// Exec runs argv inside the container without a shell, bounded by timeout and
// output size. The in-container `timeout` wrapper enforces the deadline so the
// process dies even if this client is cancelled.
func (d *DockerSandbox) Exec(ctx context.Context, id string, argv []string, timeout time.Duration, maxOutputBytes int) (ExecResult, error) {
	if len(argv) == 0 {
		return ExecResult{}, errors.New("sandbox exec: empty argv")
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	if maxOutputBytes <= 0 {
		maxOutputBytes = 40_000
	}
	secs := int(timeout.Seconds())
	if secs < 1 {
		secs = 1
	}
	args := append([]string{"exec", "-w", workspaceDir, "-e", "HOME=/tmp", containerName(id),
		"timeout", "-s", "KILL", strconv.Itoa(secs)}, argv...)

	execCtx, cancel := context.WithTimeout(ctx, timeout+15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(execCtx, d.bin(), args...)
	cmd.WaitDelay = 5 * time.Second
	var out limitedBuffer
	out.max = maxOutputBytes
	var errBuf limitedBuffer
	errBuf.max = 8192
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	err := cmd.Run()
	res := ExecResult{Output: out.buf.Bytes(), Truncated: out.truncated}
	if len(errBuf.buf.Bytes()) > 0 {
		combined := append(append([]byte{}, res.Output...), errBuf.buf.Bytes()...)
		if len(combined) > maxOutputBytes {
			combined = combined[:maxOutputBytes]
			res.Truncated = true
		}
		res.Output = combined
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			if res.ExitCode == 137 || res.ExitCode == 124 {
				res.TimedOut = true
			}
			return res, nil
		}
		if execCtx.Err() != nil && ctx.Err() == nil {
			res.ExitCode = 137
			res.TimedOut = true
			return res, nil
		}
		return res, fmt.Errorf("sandbox exec: %w", err)
	}
	return res, nil
}

// PutFile writes (or overwrites) a workspace file. relPath must already be
// validated by the tool broker; it is passed as a positional argument to a
// fixed sh wrapper so no shell interpolation of the path occurs.
func (d *DockerSandbox) PutFile(ctx context.Context, id, relPath string, content []byte) error {
	_, stderr, code, err := d.run(ctx, bytes.NewReader(content),
		"exec", "-i", "-w", workspaceDir, containerName(id),
		"sh", "-c", `mkdir -p -- "$(dirname -- "$1")" && cat > "$1"`, "_", relPath)
	if err != nil {
		return fmt.Errorf("sandbox put file: %w", err)
	}
	if code != 0 {
		if strings.Contains(string(stderr), "No such file") || strings.Contains(string(stderr), "not a directory") {
			return ErrNotFound
		}
		return fmt.Errorf("sandbox put file: exit %d: %s", code, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// GetFile reads a workspace file.
func (d *DockerSandbox) GetFile(ctx context.Context, id, relPath string) ([]byte, error) {
	stdout, stderr, code, err := d.run(ctx, nil, "exec", "-w", workspaceDir, containerName(id), "cat", "--", relPath)
	if err != nil {
		return nil, fmt.Errorf("sandbox get file: %w", err)
	}
	if code != 0 {
		msg := strings.TrimSpace(string(stderr))
		if strings.Contains(msg, "No such container") || strings.Contains(msg, "not running") || strings.Contains(msg, "Cannot connect") {
			return nil, fmt.Errorf("%w: %s", ErrNotRunning, msg)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotFound, msg)
	}
	return stdout, nil
}

// DeleteFile removes a workspace file (no-op when absent).
func (d *DockerSandbox) DeleteFile(ctx context.Context, id, relPath string) error {
	_, _, code, err := d.run(ctx, nil, "exec", "-w", workspaceDir, containerName(id), "rm", "-f", "--", relPath)
	if err != nil {
		return fmt.Errorf("sandbox delete file: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("sandbox delete file: exit %d", code)
	}
	return nil
}

// tarWalk streams the workspace tarball, calling fn for each regular file.
func (d *DockerSandbox) tarWalk(ctx context.Context, id string, fn func(name string, size int64, r io.Reader) error) error {
	cmd := exec.CommandContext(ctx, d.bin(), "exec", containerName(id), "tar", "-cf", "-", "-C", workspaceDir, "--exclude=./.git", ".")
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("sandbox snapshot: %w", err)
	}
	tr := tar.NewReader(stdout)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fmt.Errorf("sandbox snapshot: read tar: %w (%s)", err, strings.TrimSpace(errBuf.String()))
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if !hdr.FileInfo().Mode().IsRegular() {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(hdr.Name, "./"), "/")
		if name == "" || name == ".git" || strings.HasPrefix(name, ".git/") || strings.Contains(name, "/.git/") {
			continue
		}
		if err := fn(name, hdr.Size, tr); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return err
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("sandbox snapshot: %s: %w", strings.TrimSpace(errBuf.String()), err)
	}
	return nil
}

// List returns the workspace file inventory.
func (d *DockerSandbox) List(ctx context.Context, id string) ([]FileEntry, error) {
	var out []FileEntry
	err := d.tarWalk(ctx, id, func(name string, size int64, _ io.Reader) error {
		out = append(out, FileEntry{Path: name, Size: size})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sortEntries(out)
	return out, nil
}

// Snapshot returns the full workspace content, up to maxTotalBytes.
func (d *DockerSandbox) Snapshot(ctx context.Context, id string, maxTotalBytes int64) (map[string][]byte, error) {
	out := map[string][]byte{}
	var total int64
	err := d.tarWalk(ctx, id, func(name string, size int64, r io.Reader) error {
		total += size
		if maxTotalBytes > 0 && total > maxTotalBytes {
			return ErrTooLarge
		}
		data, err := io.ReadAll(io.LimitReader(r, size+1))
		if err != nil {
			return err
		}
		out[name] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func sortEntries(e []FileEntry) {
	for i := 1; i < len(e); i++ {
		for j := i; j > 0 && e[j].Path < e[j-1].Path; j-- {
			e[j], e[j-1] = e[j-1], e[j]
		}
	}
}
