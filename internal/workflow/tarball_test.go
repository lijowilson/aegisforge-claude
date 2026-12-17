package workflow

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

func makeTarGz(t *testing.T, entries map[string]string, dirs []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, d := range dirs {
		name := strings.TrimSuffix(d, "/")
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractTarballStripsPrefixAndSkipsUnsafe(t *testing.T) {
	raw := makeTarGz(t, map[string]string{
		"owner-repo-abc123/README.md":        "# hi\n",
		"owner-repo-abc123/calc/calc.go":     "package calc\n",
		"owner-repo-abc123/../evil.go":       "evil",
		"owner-repo-abc123/.git/config":      "config",
		"owner-repo-abc123/nested/.git/HEAD": "ref",
		"other-root-file.txt":                "outside prefix",
	}, []string{"owner-repo-abc123/", "owner-repo-abc123/calc/"})
	files, err := extractTarball(raw)
	if err != nil {
		t.Fatalf("extractTarball: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 safe files, got %d: %v", len(files), keys(files))
	}
	if string(files["calc/calc.go"]) != "package calc\n" || string(files["README.md"]) != "# hi\n" {
		t.Errorf("content mismatch: %v", keys(files))
	}
	if _, err := extractTarball([]byte("not gzip")); err == nil {
		t.Error("garbage tarball accepted")
	}
	empty := makeTarGz(t, map[string]string{}, []string{"owner-repo-x/"})
	if _, err := extractTarball(empty); err == nil {
		t.Error("empty tarball accepted")
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestValidateArtifacts(t *testing.T) {
	if err := validatePlan([]byte(`{"summary":"s","approach":"a","acceptance_criteria":["c"],"test_plan":["t"],"risk":"low"}`)); err != nil {
		t.Errorf("valid plan rejected: %v", err)
	}
	for _, bad := range []string{`not json`, `{"summary":"s"}`, `{"summary":"s","approach":"a","acceptance_criteria":[],"test_plan":["t"],"risk":"low"}`, `{"summary":"s","approach":"a","acceptance_criteria":["c"],"test_plan":["t"],"risk":"extreme"}`} {
		if err := validatePlan([]byte(bad)); err == nil {
			t.Errorf("bad plan accepted: %s", bad)
		}
	}
	if err := validateDeveloperResult([]byte(`{"summary":"done","files_changed":["a"]}`)); err != nil {
		t.Errorf("valid developer result rejected: %v", err)
	}
	if err := validateDeveloperResult([]byte(`{"summary":""}`)); err == nil {
		t.Error("empty developer summary accepted")
	}
	if err := validateQAReport([]byte(`{"verdict":"pass","summary":"ok"}`)); err != nil {
		t.Errorf("valid qa report rejected: %v", err)
	}
	for _, bad := range []string{`{"verdict":"maybe","summary":"ok"}`, `{"verdict":"pass","summary":""}`} {
		if err := validateQAReport([]byte(bad)); err == nil {
			t.Errorf("bad qa report accepted: %s", bad)
		}
	}
}
