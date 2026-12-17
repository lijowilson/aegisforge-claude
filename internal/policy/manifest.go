// Package policy holds AegisForge's pure, deterministic safety logic: the
// per-repository security manifest, path jails, diff gates, secret redaction
// and capability tokens. Nothing here performs I/O, which keeps it exhaustively
// unit-testable and easy to audit.
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ManifestFileName is the per-repository security manifest. It is read from
// the trusted base commit (never from the agent's working tree) and is always
// protected from modification.
const ManifestFileName = "aegisforge.yaml"

// Platform hard limits. A repository manifest may only tighten these.
const (
	MaxManifestTimeoutSeconds = 300
	MaxManifestOutputBytes    = 100_000
	MaxManifestFiles          = 100
	MaxManifestChangedLines   = 10_000
	MaxManifestFileBytes      = 2 * 1024 * 1024
	MaxArgvLen                = 64
	MaxArgLen                 = 4096
)

// Manifest is the parsed per-repository security policy.
type Manifest struct {
	Version        int        `yaml:"version" json:"version"`
	Commands       Commands   `yaml:"commands" json:"commands"`
	TestCommands   [][]string `yaml:"test_commands" json:"test_commands"`
	ProtectedPaths []string   `yaml:"protected_paths" json:"protected_paths"`
	AllowedPaths   []string   `yaml:"allowed_paths" json:"allowed_paths"`
	Limits         Limits     `yaml:"limits" json:"limits"`
}

// Commands restricts what the agent may execute inside the sandbox.
type Commands struct {
	Allow             [][]string `yaml:"allow" json:"allow"`
	MaxTimeoutSeconds int        `yaml:"max_timeout_seconds" json:"max_timeout_seconds"`
	MaxOutputBytes    int        `yaml:"max_output_bytes" json:"max_output_bytes"`
}

// Limits bounds the size of a change the policy gate will accept.
type Limits struct {
	MaxFiles        int `yaml:"max_files" json:"max_files"`
	MaxChangedLines int `yaml:"max_changed_lines" json:"max_changed_lines"`
	MaxFileBytes    int `yaml:"max_file_bytes" json:"max_file_bytes"`
}

// Summary is the redacted view of a manifest handed to the Python runtime so
// prompts can describe the rules. It is not used for enforcement.
type Summary struct {
	AllowedCommands [][]string `json:"allowed_commands"`
	TestCommands    [][]string `json:"test_commands"`
	ProtectedPaths  []string   `json:"protected_paths"`
	Limits          Limits     `json:"limits"`
}

// Summary builds the prompt-facing view of the manifest.
func (m Manifest) Summary() Summary {
	return Summary{
		AllowedCommands: nonNilArgv(m.Commands.Allow),
		TestCommands:    nonNilArgv(m.TestCommands),
		ProtectedPaths:  nonNilStrings(m.ProtectedPaths),
		Limits:          m.Limits,
	}
}

// DefaultManifest is the safe fallback when a repository has no
// aegisforge.yaml: code edits are allowed within generous default limits, but
// no commands may execute and protected paths stay locked.
func DefaultManifest() Manifest {
	return Manifest{
		Version: 1,
		Commands: Commands{
			Allow:             [][]string{},
			MaxTimeoutSeconds: 60,
			MaxOutputBytes:    40_000,
		},
		TestCommands:   [][]string{},
		ProtectedPaths: append([]string{}, defaultProtectedPaths...),
		AllowedPaths:   []string{"**"},
		Limits: Limits{
			MaxFiles:        15,
			MaxChangedLines: 800,
			MaxFileBytes:    512 * 1024,
		},
	}
}

var defaultProtectedPaths = []string{
	".github/**",
	".git/**",
	ManifestFileName,
	"**/CODEOWNERS",
}

// bannedBinaries are executables the platform refuses to run inside any
// sandbox regardless of what a repository manifest allows. The sandbox itself
// is the real boundary (no network, read-only root, no capabilities);
// this list removes the most obvious lateral-movement primitives.
var bannedBinaries = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ash": true,
	"ksh": true, "fish": true, "csh": true, "tcsh": true,
	"env": true, "xargs": true, "timeout": true, "nohup": true, "setsid": true,
	"sudo": true, "su": true, "doas": true,
	"curl": true, "wget": true, "nc": true, "ncat": true, "netcat": true,
	"ncat.exe": true, "socat": true, "ssh": true, "scp": true, "sftp": true,
	"rsync": true, "telnet": true, "ftp": true,
	"docker": true, "podman": true, "kubectl": true, "nsenter": true, "unshare": true,
	"chroot": true, "mount": true, "umount": true,
	"git": true, "rm": true, "mv": true, "dd": true, "mkfs": true,
	"script": true, "expect": true,
}

// ErrInvalidManifest is wrapped by ParseManifest on validation failures.
var ErrInvalidManifest = errors.New("invalid repository manifest")

// ParseManifest decodes and validates an aegisforge.yaml document. Unknown
// keys are rejected so typos fail closed instead of silently weakening policy.
func ParseManifest(data []byte) (Manifest, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return DefaultManifest(), nil
	}
	m := DefaultManifest()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	return m.Normalize(), nil
}

// Validate checks the manifest against platform hard limits.
func (m Manifest) Validate() error {
	if m.Version != 1 {
		return fmt.Errorf("version must be 1, got %d", m.Version)
	}
	if m.Commands.MaxTimeoutSeconds < 0 || m.Commands.MaxTimeoutSeconds > MaxManifestTimeoutSeconds {
		return fmt.Errorf("commands.max_timeout_seconds must be within 0..%d", MaxManifestTimeoutSeconds)
	}
	if m.Commands.MaxOutputBytes < 0 || m.Commands.MaxOutputBytes > MaxManifestOutputBytes {
		return fmt.Errorf("commands.max_output_bytes must be within 0..%d", MaxManifestOutputBytes)
	}
	if m.Limits.MaxFiles <= 0 || m.Limits.MaxFiles > MaxManifestFiles {
		return fmt.Errorf("limits.max_files must be within 1..%d", MaxManifestFiles)
	}
	if m.Limits.MaxChangedLines <= 0 || m.Limits.MaxChangedLines > MaxManifestChangedLines {
		return fmt.Errorf("limits.max_changed_lines must be within 1..%d", MaxManifestChangedLines)
	}
	if m.Limits.MaxFileBytes <= 0 || m.Limits.MaxFileBytes > MaxManifestFileBytes {
		return fmt.Errorf("limits.max_file_bytes must be within 1..%d", MaxManifestFileBytes)
	}
	for _, argv := range m.Commands.Allow {
		if err := validateAllowEntry(argv); err != nil {
			return fmt.Errorf("commands.allow: %w", err)
		}
	}
	for _, argv := range m.TestCommands {
		if ok, reason := CommandAllowed(argv, m); !ok {
			return fmt.Errorf("test_commands entry %q is not allowed: %s", strings.Join(argv, " "), reason)
		}
	}
	for _, p := range m.ProtectedPaths {
		if _, err := path.Match(p, ""); err != nil && !strings.Contains(err.Error(), "bad pattern") {
			return fmt.Errorf("protected_paths %q: invalid pattern", p)
		}
	}
	for _, p := range m.AllowedPaths {
		if p == "" {
			return errors.New("allowed_paths entries must not be empty")
		}
	}
	return nil
}

// Normalize fills defaults after parsing and returns the finished manifest.
func (m Manifest) Normalize() Manifest {
	if len(m.AllowedPaths) == 0 {
		m.AllowedPaths = []string{"**"}
	}
	// Platform-protected paths are always enforced in addition to any
	// repository-specific ones.
	seen := map[string]bool{}
	for _, p := range m.ProtectedPaths {
		seen[p] = true
	}
	for _, p := range defaultProtectedPaths {
		if !seen[p] {
			m.ProtectedPaths = append(m.ProtectedPaths, p)
			seen[p] = true
		}
	}
	if m.Commands.Allow == nil {
		m.Commands.Allow = [][]string{}
	}
	if m.TestCommands == nil {
		m.TestCommands = [][]string{}
	}
	return m
}

func validateAllowEntry(argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty argv entry")
	}
	for _, a := range argv {
		if a == "" {
			return errors.New("argv entries must not contain empty strings")
		}
		if len(a) > MaxArgLen {
			return fmt.Errorf("argv entry longer than %d bytes", MaxArgLen)
		}
		if strings.ContainsRune(a, 0) {
			return errors.New("argv entries must not contain NUL bytes")
		}
	}
	if bannedBinaries[binName(argv[0])] {
		return fmt.Errorf("binary %q is banned by platform policy", argv[0])
	}
	return nil
}

func binName(arg0 string) string {
	b := path.Base(arg0)
	b = strings.TrimSuffix(strings.ToLower(b), ".exe")
	return b
}

// CommandAllowed reports whether argv matches the manifest's allowlist and
// passes the platform denylist. A manifest entry is an argv prefix: the agent
// may append arguments but cannot switch binaries or subcommands.
func CommandAllowed(argv []string, m Manifest) (bool, string) {
	if len(argv) == 0 {
		return false, "empty command"
	}
	if len(argv) > MaxArgvLen {
		return false, fmt.Sprintf("command has more than %d arguments", MaxArgvLen)
	}
	for _, a := range argv {
		if a == "" {
			return false, "empty argument"
		}
		if len(a) > MaxArgLen {
			return false, fmt.Sprintf("argument longer than %d bytes", MaxArgLen)
		}
		if strings.ContainsRune(a, 0) {
			return false, "argument contains NUL byte"
		}
	}
	if bannedBinaries[binName(argv[0])] {
		return false, fmt.Sprintf("binary %q is banned by platform policy", argv[0])
	}
	for _, prefix := range m.Commands.Allow {
		if len(prefix) == 0 || len(argv) < len(prefix) {
			continue
		}
		match := true
		for i := range prefix {
			if argv[i] != prefix[i] {
				match = false
				break
			}
		}
		if match {
			return true, ""
		}
	}
	return false, "command is not in the repository manifest's commands.allow list"
}

func nonNilArgv(in [][]string) [][]string {
	if in == nil {
		return [][]string{}
	}
	return in
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// TokenTTLSeconds is a tiny helper used in tests.
func TokenTTLSeconds(d time.Duration) int64 { return int64(d / time.Second) }
