package policy

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// Change statuses.
const (
	StatusAdded    = "added"
	StatusModified = "modified"
	StatusDeleted  = "deleted"
)

// Change is a single file difference between the base commit and the agent's
// workspace.
type Change struct {
	Path         string
	Status       string
	Content      []byte // nil for deletions
	Size         int
	Binary       bool
	AddedLines   int
	DeletedLines int
}

// ComputeChanges compares the base snapshot with the current sandbox snapshot.
// The result is sorted by path so policy reports are deterministic.
func ComputeChanges(base, current map[string][]byte) []Change {
	var out []Change
	for p, cur := range current {
		if p == "" {
			continue
		}
		old, existed := base[p]
		if existed && bytes.Equal(old, cur) {
			continue
		}
		ch := Change{
			Path:    p,
			Content: cur,
			Size:    len(cur),
			Binary:  isBinary(cur),
		}
		if !existed {
			ch.Status = StatusAdded
			ch.AddedLines = countLines(cur)
		} else {
			ch.Status = StatusModified
			ch.AddedLines, ch.DeletedLines = lineDelta(old, cur)
		}
		out = append(out, ch)
	}
	for p, old := range base {
		if _, still := current[p]; still {
			continue
		}
		out = append(out, Change{
			Path:         p,
			Status:       StatusDeleted,
			Size:         len(old),
			Binary:       isBinary(old),
			DeletedLines: countLines(old),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// PolicyReport is the outcome of the diff gate.
type PolicyReport struct {
	Passed       bool     `json:"passed"`
	Violations   []string `json:"violations"`
	FilesChanged int      `json:"files_changed"`
	LinesChanged int      `json:"lines_changed"`
	Files        []string `json:"files"`
}

// Evaluate applies the manifest limits to a computed change set. It is the
// last automated gate before a pull request is opened; a violation means no PR.
func Evaluate(m Manifest, changes []Change) PolicyReport {
	rep := PolicyReport{Passed: true, Violations: []string{}, FilesChanged: len(changes), Files: make([]string, 0, len(changes))}
	if len(changes) == 0 {
		rep.Violations = append(rep.Violations, "no changes were made")
	}
	totalLines := 0
	for _, ch := range changes {
		rep.Files = append(rep.Files, fmt.Sprintf("%s (%s)", ch.Path, ch.Status))
		totalLines += ch.AddedLines + ch.DeletedLines
		if ch.Binary {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: binary files may not be changed", ch.Path))
		}
		if ch.Size > m.Limits.MaxFileBytes {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: size %d exceeds max_file_bytes %d", ch.Path, ch.Size, m.Limits.MaxFileBytes))
		}
		if IsProtected(ch.Path, m) {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: protected path may not be changed", ch.Path))
		}
		if !IsAllowedPath(ch.Path, m) {
			rep.Violations = append(rep.Violations, fmt.Sprintf("%s: outside allowed_paths", ch.Path))
		}
	}
	rep.LinesChanged = totalLines
	if len(changes) > m.Limits.MaxFiles {
		rep.Violations = append(rep.Violations, fmt.Sprintf("%d files changed exceeds max_files %d", len(changes), m.Limits.MaxFiles))
	}
	if totalLines > m.Limits.MaxChangedLines {
		rep.Violations = append(rep.Violations, fmt.Sprintf("%d changed lines exceeds max_changed_lines %d", totalLines, m.Limits.MaxChangedLines))
	}
	rep.Passed = len(rep.Violations) == 0
	return rep
}

func isBinary(b []byte) bool {
	n := len(b)
	if n > 8000 {
		n = 8000
	}
	return bytes.IndexByte(b[:n], 0) >= 0
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func splitLines(b []byte) []string {
	s := string(b)
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

// lineDelta returns (added, deleted) using an LCS line diff. For very large
// inputs it falls back to a conservative approximation so the gate stays fast.
func lineDelta(oldB, newB []byte) (added, deleted int) {
	a, b := splitLines(oldB), splitLines(newB)
	if len(a)*len(b) > 4_000_000 {
		return len(b), len(a)
	}
	// DP with rolling rows; only the LCS length is needed.
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
			} else if prev[j] >= cur[j-1] {
				cur[j] = prev[j]
			} else {
				cur[j] = cur[j-1]
			}
		}
		prev, cur = cur, prev
	}
	lcs := prev[len(b)]
	return len(b) - lcs, len(a) - lcs
}
