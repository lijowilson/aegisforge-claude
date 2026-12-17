package policy

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// ErrPathDenied is returned for paths outside the repository jail.
var ErrPathDenied = errors.New("path denied")

// ErrProtectedPath is returned when a write targets a protected path.
var ErrProtectedPath = errors.New("protected path")

// ErrInvalidPath is returned for malformed paths.
var ErrInvalidPath = errors.New("invalid path")

// CleanRelPath validates a repository-relative path and returns its canonical
// form (forward slashes, no leading "./"). It rejects absolute paths, ".."
// traversal, backslashes, NUL bytes, and any path inside .git.
func CleanRelPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidPath)
	}
	if len(p) > 1024 {
		return "", fmt.Errorf("%w: path too long", ErrInvalidPath)
	}
	if strings.ContainsRune(p, 0) || strings.Contains(p, "\\") {
		return "", fmt.Errorf("%w: path contains forbidden characters", ErrInvalidPath)
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("%w: absolute paths are not allowed", ErrPathDenied)
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: path escapes the repository", ErrPathDenied)
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".git" {
			return "", fmt.Errorf("%w: .git is not accessible", ErrPathDenied)
		}
	}
	return clean, nil
}

// CleanDirPath validates a directory path for listing/searching. "." is
// allowed and means the repository root.
func CleanDirPath(p string) (string, error) {
	if p == "" || p == "." {
		return ".", nil
	}
	return CleanRelPath(strings.TrimSuffix(p, "/"))
}

// IsProtected reports whether p matches any protected-path pattern. The
// repository's aegisforge.yaml is always protected.
func IsProtected(p string, m Manifest) bool {
	if p == ManifestFileName {
		return true
	}
	for _, pat := range m.ProtectedPaths {
		if ok, err := doublestar.Match(pat, p); err == nil && ok {
			return true
		}
	}
	return false
}

// IsAllowedPath reports whether p matches at least one allowed-path pattern.
func IsAllowedPath(p string, m Manifest) bool {
	patterns := m.AllowedPaths
	if len(patterns) == 0 {
		patterns = []string{"**"}
	}
	for _, pat := range patterns {
		if ok, err := doublestar.Match(pat, p); err == nil && ok {
			return true
		}
	}
	return false
}

// CheckWritable rejects protected or disallowed paths for write operations.
func CheckWritable(p string, m Manifest) (string, error) {
	clean, err := CleanRelPath(p)
	if err != nil {
		return "", err
	}
	if IsProtected(clean, m) {
		return "", fmt.Errorf("%w: %s", ErrProtectedPath, clean)
	}
	if !IsAllowedPath(clean, m) {
		return "", fmt.Errorf("%w: %s is outside allowed_paths", ErrPathDenied, clean)
	}
	return clean, nil
}
