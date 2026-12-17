package workflow

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/lijowilson/aegisforge-claude/internal/policy"
)

const (
	maxTarFiles      = 20_000
	maxTarTotalBytes = 200 << 20
	maxTarFileBytes  = 8 << 20
)

// extractTarball turns a GitHub tarball (gzip-compressed tar with a single
// top-level prefix directory) into a clean repo-relative file map. It never
// writes to disk and rejects traversal paths.
func extractTarball(data []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("tarball: gzip: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	var total int64
	count := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("tarball: read: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		// GitHub tarballs wrap everything in "<owner>-<repo>-<sha>/".
		_, rest, ok := strings.Cut(name, "/")
		if !ok || rest == "" {
			continue
		}
		clean, err := policy.CleanRelPath(rest)
		if err != nil {
			continue // skip unsafe names (traversal, .git internals)
		}
		if hdr.Size > maxTarFileBytes {
			return nil, fmt.Errorf("tarball: file %s exceeds %d bytes", clean, maxTarFileBytes)
		}
		count++
		if count > maxTarFiles {
			return nil, errors.New("tarball: too many files")
		}
		total += hdr.Size
		if total > maxTarTotalBytes {
			return nil, errors.New("tarball: repository exceeds size limit")
		}
		content, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
		if err != nil {
			return nil, fmt.Errorf("tarball: read %s: %w", clean, err)
		}
		files[clean] = content
	}
	if len(files) == 0 {
		return nil, errors.New("tarball: no files found")
	}
	return files, nil
}
