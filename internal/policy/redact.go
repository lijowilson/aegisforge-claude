package policy

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

var redactPatterns = []*regexp.Regexp{
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`sk-or-v1-[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`sk-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)(authorization\s*:\s*(bearer|token)\s+)[^\s"']+`),
	regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|secret|password|passwd|token)\s*[:=]\s*["']?)[^\s"',}]{8,}`),
}

// Redact replaces anything that looks like a credential with [REDACTED].
// It is applied to audit payloads, tool arguments, and error messages before
// they are persisted or logged.
func Redact(s string) string {
	for _, re := range redactPatterns {
		if re.NumSubexp() > 0 {
			s = re.ReplaceAllString(s, "${1}[REDACTED]")
		} else {
			s = re.ReplaceAllString(s, "[REDACTED]")
		}
	}
	return s
}

// Truncate shortens s to at most maxBytes, respecting UTF-8 boundaries, and
// appends a marker when it was cut.
func Truncate(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const marker = "\n...[truncated]"
	budget := maxBytes - len(marker)
	if budget < 0 {
		// Not enough room for the marker: return a hard cut at the byte cap.
		cut := s[:maxBytes]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		return cut
	}
	cut := s[:budget]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	if len(s)-len(cut) > 0 {
		return cut + marker
	}
	return cut
}

// TruncateKeepTail keeps the beginning of s and appends a marker. It exists
// as a named helper for readability at call sites that cap stored payloads.
func TruncateKeepTail(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return Truncate(s, maxBytes)
}

// ContainsSecretLike reports whether s would be changed by Redact.
func ContainsSecretLike(s string) bool {
	return Redact(s) != s || strings.Contains(s, "[REDACTED]")
}
