// Package config loads AegisForge control-plane configuration from the
// environment. Every secret lives here and nowhere else: the Python agent
// runtime never receives model keys, GitHub tokens, or database credentials.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// FakeRepoSpec describes one repository served by the in-memory fake GitHub
// client (used for local demos and tests). Value format: "<dir>:<branch>".
type FakeRepoSpec struct {
	FullName      string
	Dir           string
	DefaultBranch string
}

// Config is the fully-resolved control-plane configuration.
type Config struct {
	Env                string
	ListenAddr         string
	InternalListenAddr string
	DatabaseURL        string
	AdminToken         string
	InternalSecret     string
	AgentRuntimeURL    string

	// Admin console authentication and settings encryption.
	AdminUser          string
	AdminPassword      string
	AdminPasswordHash  string
	EncryptionKey      string
	SessionTTL         time.Duration
	SessionIdleTimeout time.Duration
	CookieSecure       string // "auto" | "true" | "false"
	LoginMaxAttempts   int
	LoginWindow        time.Duration

	AllowedRepos         []string
	TriggerLabelDefault  string
	MinTriggerPermission string

	GitHubMode                 string // "real" | "fake"
	GitHubToken                string
	GitHubAppID                int64
	GitHubAppInstallationID    int64
	GitHubAppPrivateKeyPath    string
	GitHubAPIBaseURL           string
	WebhookSecret              string
	FakeRepos                  []FakeRepoSpec
	FakeDefaultPermission      string
	GitHubCommentOnIssueUpdate bool

	ModelProvider       string // "openrouter" | "openai" | "fake"
	ModelBaseURL        string
	ModelAPIKey         string
	ModelArchitect      string
	ModelDeveloper      string
	ModelQA             string
	ModelMaxTokens      int
	ModelTimeout        time.Duration
	PricingJSON         string
	FakeModelScriptPath string

	RunBudgetUSD             float64
	MaxModelCallsPerRun      int
	DailyBudgetUSD           float64
	MaxTasksPerActorPerHour  int
	MaxConcurrentRunsPerRepo int
	MaxConcurrentRuns        int
	MaxQAIIterations         int
	RunTimeout               time.Duration

	MaxTurnsArchitect     int
	MaxTurnsDeveloper     int
	MaxTurnsQA            int
	MaxToolCallsArchitect int
	MaxToolCallsDeveloper int
	MaxToolCallsQA        int
	InvocationTimeout     time.Duration

	TokenTTL time.Duration

	SandboxImage          string
	SandboxRuntime        string
	SandboxMemoryMB       int
	SandboxCPUs           float64
	SandboxPidsLimit      int
	SandboxWorkspaceMB    int
	SandboxTempMB         int
	SandboxCommandTimeout time.Duration
}

// IsDev reports whether the control plane runs in development mode.
func (c Config) IsDev() bool { return c.Env == "dev" }

// Load reads configuration from the process environment.
func Load() (Config, error) {
	c := Config{}
	var errs []error
	get := func(key, def string) string {
		if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
			return v
		}
		return def
	}
	getInt := func(key string, def int) int {
		v := get(key, "")
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return def
		}
		return n
	}
	getInt64 := func(key string, def int64) int64 {
		v := get(key, "")
		if v == "" {
			return def
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return def
		}
		return n
	}
	getFloat := func(key string, def float64) float64 {
		v := get(key, "")
		if v == "" {
			return def
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return def
		}
		return f
	}
	getDur := func(key string, def time.Duration) time.Duration {
		v := get(key, "")
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			return def
		}
		return d
	}

	c.Env = get("AEGIS_ENV", "dev")
	c.ListenAddr = get("AEGIS_LISTEN_ADDR", ":8080")
	c.InternalListenAddr = get("AEGIS_INTERNAL_LISTEN_ADDR", ":8081")
	c.DatabaseURL = get("AEGIS_DATABASE_URL", "postgres://aegis:aegis@localhost:55432/aegis?sslmode=disable")
	c.AdminToken = get("AEGIS_ADMIN_TOKEN", "dev-admin-token")
	c.InternalSecret = get("AEGIS_INTERNAL_SECRET", "dev-internal-secret-change-me")
	c.AgentRuntimeURL = strings.TrimRight(get("AEGIS_AGENT_RUNTIME_URL", "http://127.0.0.1:8090"), "/")

	c.AdminUser = get("AEGIS_ADMIN_USER", "admin")
	c.AdminPassword = get("AEGIS_ADMIN_PASSWORD", "dev-admin-password")
	c.AdminPasswordHash = get("AEGIS_ADMIN_PASSWORD_HASH", "")
	c.EncryptionKey = get("AEGIS_ENCRYPTION_KEY", "")
	c.SessionTTL = getDur("AEGIS_SESSION_TTL", 12*time.Hour)
	c.SessionIdleTimeout = getDur("AEGIS_SESSION_IDLE_TIMEOUT", 30*time.Minute)
	c.CookieSecure = strings.ToLower(get("AEGIS_COOKIE_SECURE", "auto"))
	c.LoginMaxAttempts = getInt("AEGIS_LOGIN_MAX_ATTEMPTS", 5)
	c.LoginWindow = getDur("AEGIS_LOGIN_WINDOW", 15*time.Minute)

	c.AllowedRepos = splitList(get("AEGIS_ALLOWED_REPOS", ""))
	c.TriggerLabelDefault = get("AEGIS_TRIGGER_LABEL", "aegisforge")
	c.MinTriggerPermission = get("AEGIS_MIN_TRIGGER_PERMISSION", "write")

	c.GitHubMode = strings.ToLower(get("AEGIS_GITHUB_MODE", "real"))
	c.GitHubToken = get("AEGIS_GITHUB_TOKEN", os.Getenv("GITHUB_TOKEN"))
	c.GitHubAppID = getInt64("AEGIS_GITHUB_APP_ID", 0)
	c.GitHubAppInstallationID = getInt64("AEGIS_GITHUB_APP_INSTALLATION_ID", 0)
	c.GitHubAppPrivateKeyPath = get("AEGIS_GITHUB_APP_PRIVATE_KEY_PATH", "")
	c.GitHubAPIBaseURL = strings.TrimRight(get("AEGIS_GITHUB_API_BASE_URL", "https://api.github.com"), "/")
	c.WebhookSecret = get("AEGIS_WEBHOOK_SECRET", "")
	c.FakeDefaultPermission = get("AEGIS_FAKE_DEFAULT_PERMISSION", "admin")
	c.GitHubCommentOnIssueUpdate = get("AEGIS_COMMENT_ON_ISSUE", "true") == "true"
	for _, raw := range splitList(get("AEGIS_FAKE_REPOS", "")) {
		name, rest, ok := strings.Cut(raw, "=")
		if !ok {
			errs = append(errs, fmt.Errorf("AEGIS_FAKE_REPOS entry %q must be name=dir:branch", raw))
			continue
		}
		dir, branch, ok := strings.Cut(rest, ":")
		if !ok {
			branch = "main"
		}
		c.FakeRepos = append(c.FakeRepos, FakeRepoSpec{FullName: name, Dir: dir, DefaultBranch: branch})
	}

	c.ModelProvider = strings.ToLower(get("AEGIS_MODEL_PROVIDER", "openrouter"))
	switch c.ModelProvider {
	case "openrouter":
		c.ModelBaseURL = strings.TrimRight(get("AEGIS_MODEL_BASE_URL", "https://openrouter.ai/api/v1"), "/")
		c.ModelAPIKey = get("AEGIS_MODEL_API_KEY", os.Getenv("OPENROUTER_API_KEY"))
	case "openai":
		c.ModelBaseURL = strings.TrimRight(get("AEGIS_MODEL_BASE_URL", "https://api.openai.com/v1"), "/")
		c.ModelAPIKey = get("AEGIS_MODEL_API_KEY", os.Getenv("OPENAI_API_KEY"))
	case "fake":
		c.ModelBaseURL = ""
		c.ModelAPIKey = ""
	default:
		errs = append(errs, fmt.Errorf("AEGIS_MODEL_PROVIDER %q: supported values are openrouter, openai, fake", c.ModelProvider))
	}
	c.ModelArchitect = get("AEGIS_MODEL_ARCHITECT", "anthropic/claude-opus-5-5")
	c.ModelDeveloper = get("AEGIS_MODEL_DEVELOPER", "anthropic/claude-opus-5-5")
	c.ModelQA = get("AEGIS_MODEL_QA", "anthropic/claude-opus-5-5")
	c.ModelMaxTokens = getInt("AEGIS_MODEL_MAX_TOKENS", 16000)
	c.ModelTimeout = getDur("AEGIS_MODEL_TIMEOUT", 240*time.Second)
	c.PricingJSON = get("AEGIS_PRICING_JSON", "")
	c.FakeModelScriptPath = get("AEGIS_FAKE_MODEL_SCRIPT", "")

	c.RunBudgetUSD = getFloat("AEGIS_RUN_BUDGET_USD", 3.0)
	c.MaxModelCallsPerRun = getInt("AEGIS_MAX_MODEL_CALLS_PER_RUN", 60)
	c.DailyBudgetUSD = getFloat("AEGIS_DAILY_BUDGET_USD", 25.0)
	c.MaxTasksPerActorPerHour = getInt("AEGIS_MAX_TASKS_PER_ACTOR_PER_HOUR", 5)
	c.MaxConcurrentRunsPerRepo = getInt("AEGIS_MAX_CONCURRENT_RUNS_PER_REPO", 1)
	c.MaxConcurrentRuns = getInt("AEGIS_MAX_CONCURRENT_RUNS", 2)
	c.MaxQAIIterations = getInt("AEGIS_MAX_QA_ITERATIONS", 2)
	c.RunTimeout = getDur("AEGIS_RUN_TIMEOUT", 30*time.Minute)

	c.MaxTurnsArchitect = getInt("AEGIS_MAX_TURNS_ARCHITECT", 16)
	c.MaxTurnsDeveloper = getInt("AEGIS_MAX_TURNS_DEVELOPER", 32)
	c.MaxTurnsQA = getInt("AEGIS_MAX_TURNS_QA", 24)
	c.MaxToolCallsArchitect = getInt("AEGIS_MAX_TOOL_CALLS_ARCHITECT", 24)
	c.MaxToolCallsDeveloper = getInt("AEGIS_MAX_TOOL_CALLS_DEVELOPER", 80)
	c.MaxToolCallsQA = getInt("AEGIS_MAX_TOOL_CALLS_QA", 48)
	c.InvocationTimeout = getDur("AEGIS_INVOCATION_TIMEOUT", 10*time.Minute)
	c.TokenTTL = getDur("AEGIS_TOKEN_TTL", 15*time.Minute)

	c.SandboxImage = get("AEGIS_SANDBOX_IMAGE", "aegisforge/sandbox:local")
	c.SandboxRuntime = get("AEGIS_SANDBOX_RUNTIME", "") // e.g. "runsc" for gVisor
	c.SandboxMemoryMB = getInt("AEGIS_SANDBOX_MEMORY_MB", 2048)
	c.SandboxCPUs = getFloat("AEGIS_SANDBOX_CPUS", 2.0)
	c.SandboxPidsLimit = getInt("AEGIS_SANDBOX_PIDS_LIMIT", 256)
	c.SandboxWorkspaceMB = getInt("AEGIS_SANDBOX_WORKSPACE_MB", 512)
	c.SandboxTempMB = getInt("AEGIS_SANDBOX_TEMP_MB", 512)
	c.SandboxCommandTimeout = getDur("AEGIS_SANDBOX_COMMAND_TIMEOUT", 180*time.Second)

	// Strict checks outside development.
	if c.Env != "dev" {
		if c.AdminToken == "dev-admin-token" || c.AdminToken == "" {
			errs = append(errs, errors.New("AEGIS_ADMIN_TOKEN must be set to a strong secret outside dev"))
		}
		if c.AdminPasswordHash == "" && (c.AdminPassword == "dev-admin-password" || len(c.AdminPassword) < 12) {
			errs = append(errs, errors.New("AEGIS_ADMIN_PASSWORD (>= 12 chars) or AEGIS_ADMIN_PASSWORD_HASH must be set outside dev"))
		}
		if c.EncryptionKey == "" {
			errs = append(errs, errors.New("AEGIS_ENCRYPTION_KEY must be set outside dev (base64-encoded 32-byte key)"))
		}
		if c.InternalSecret == "dev-internal-secret-change-me" || len(c.InternalSecret) < 16 {
			errs = append(errs, errors.New("AEGIS_INTERNAL_SECRET must be set (>=16 chars) outside dev"))
		}
		if c.GitHubMode == "real" && c.WebhookSecret == "" {
			errs = append(errs, errors.New("AEGIS_WEBHOOK_SECRET must be set in real GitHub mode"))
		}
		if c.ModelProvider != "fake" && c.ModelAPIKey == "" {
			errs = append(errs, errors.New("AEGIS_MODEL_API_KEY (or provider key) must be set outside dev"))
		}
	}
	return c, errors.Join(errs...)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// PermissionRank orders GitHub repository permission levels.
func PermissionRank(p string) int {
	switch strings.ToLower(p) {
	case "admin":
		return 5
	case "maintain":
		return 4
	case "write", "push":
		return 3
	case "triage":
		return 2
	case "read", "pull":
		return 1
	default:
		return 0
	}
}
