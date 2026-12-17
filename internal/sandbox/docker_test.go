package sandbox

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestDockerSandboxLifecycle exercises the real Docker sandbox. It is opt-in
// because it requires a Docker daemon and the sandbox image:
//
//	docker build -t aegisforge/sandbox:local sandbox/
//	AEGIS_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerSandbox -v
func TestDockerSandboxLifecycle(t *testing.T) {
	if os.Getenv("AEGIS_TEST_DOCKER") != "1" {
		t.Skip("AEGIS_TEST_DOCKER not set; skipping real Docker sandbox test")
	}
	ctx := context.Background()
	image := os.Getenv("AEGIS_TEST_SANDBOX_IMAGE")
	if image == "" {
		image = "aegisforge/sandbox:local"
	}
	sbx := NewDockerSandbox()
	id, err := sbx.Create(ctx, Spec{ID: "itest-" + time.Now().Format("150405"), Image: image, MemoryMB: 1024, CPUs: 1, PidsLimit: 128, WorkspaceMB: 256, TempMB: 256})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() { _ = sbx.Destroy(context.Background(), id) }()

	if alive, err := sbx.Alive(ctx, id); err != nil || !alive {
		t.Fatalf("Alive = %v, %v", alive, err)
	}

	files := map[string][]byte{
		"go.mod":            []byte("module example.com/itest\n\ngo 1.22\n"),
		"calc/calc.go":      []byte("package calc\n\nfunc Add(a, b int) int { return a + b }\n"),
		"calc/calc_test.go": []byte("package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad\") } }\n"),
		"README.md":         []byte("# itest\n"),
	}
	if err := sbx.Seed(ctx, id, files); err != nil {
		t.Fatalf("Seed: %v", err)
	}
	got, err := sbx.GetFile(ctx, id, "calc/calc.go")
	if err != nil || string(got) != string(files["calc/calc.go"]) {
		t.Fatalf("GetFile = %q, %v", got, err)
	}
	if _, err := sbx.GetFile(ctx, id, "missing.go"); err == nil {
		t.Fatal("GetFile missing should fail")
	} else if strings.Contains(err.Error(), "sandbox unavailable") {
		t.Fatalf("missing file misclassified: %v", err)
	}

	// PutFile creates nested directories and overwrites.
	if err := sbx.PutFile(ctx, id, "calc/extra/more.go", []byte("package extra\n")); err != nil {
		t.Fatalf("PutFile nested: %v", err)
	}
	if err := sbx.PutFile(ctx, id, "README.md", []byte("# changed\n")); err != nil {
		t.Fatalf("PutFile overwrite: %v", err)
	}
	if err := sbx.DeleteFile(ctx, id, "README.md"); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}

	entries, err := sbx.List(ctx, id)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	paths := map[string]bool{}
	for _, e := range entries {
		paths[e.Path] = true
	}
	for _, want := range []string{"go.mod", "calc/calc.go", "calc/calc_test.go", "calc/extra/more.go"} {
		if !paths[want] {
			t.Errorf("List missing %s: %+v", want, entries)
		}
	}
	if paths["README.md"] {
		t.Error("deleted file still listed")
	}

	snap, err := sbx.Snapshot(ctx, id, 1<<20)
	if err != nil || string(snap["calc/calc.go"]) != string(files["calc/calc.go"]) {
		t.Fatalf("Snapshot wrong: %v (keys=%d)", err, len(snap))
	}

	// Go toolchain works offline inside the sandbox.
	res, err := sbx.Exec(ctx, id, []string{"go", "test", "./..."}, 90*time.Second, 40000)
	if err != nil {
		t.Fatalf("Exec go test: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("go test failed: exit=%d out=%s", res.ExitCode, res.Output)
	}

	// The root filesystem is read-only.
	res, err = sbx.Exec(ctx, id, []string{"touch", "/etc/should-fail"}, 10*time.Second, 4096)
	if err != nil {
		t.Fatalf("Exec touch: %v", err)
	}
	if res.ExitCode == 0 {
		t.Error("read-only root filesystem allowed a write to /etc")
	}

	// Commands are killed at the timeout.
	start := time.Now()
	res, err = sbx.Exec(ctx, id, []string{"sleep", "10"}, 1*time.Second, 4096)
	if err != nil {
		t.Fatalf("Exec sleep: %v", err)
	}
	if !res.TimedOut || (res.ExitCode != 137 && res.ExitCode != 124) {
		t.Errorf("timeout not enforced: %+v", res)
	}
	if time.Since(start) > 6*time.Second {
		t.Errorf("timeout took too long: %s", time.Since(start))
	}

	if err := sbx.Destroy(ctx, id); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	if alive, _ := sbx.Alive(ctx, id); alive {
		t.Error("sandbox still alive after Destroy")
	}
}
