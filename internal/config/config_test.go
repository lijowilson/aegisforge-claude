package config

import "testing"

func clearAegisEnv(t *testing.T) {
	t.Helper()
	keys := []string{
		"AEGIS_ENV", "AEGIS_LISTEN_ADDR", "AEGIS_INTERNAL_LISTEN_ADDR", "AEGIS_DATABASE_URL", "AEGIS_ADMIN_TOKEN",
		"AEGIS_INTERNAL_SECRET", "AEGIS_AGENT_RUNTIME_URL", "AEGIS_ALLOWED_REPOS", "AEGIS_TRIGGER_LABEL",
		"AEGIS_MIN_TRIGGER_PERMISSION", "AEGIS_GITHUB_MODE", "AEGIS_GITHUB_TOKEN", "GITHUB_TOKEN", "AEGIS_WEBHOOK_SECRET",
		"AEGIS_FAKE_REPOS", "AEGIS_MODEL_PROVIDER", "AEGIS_MODEL_API_KEY", "OPENROUTER_API_KEY", "AEGIS_FAKE_MODEL_SCRIPT",
		"AEGIS_RUN_BUDGET_USD", "AEGIS_MAX_CONCURRENT_RUNS", "AEGIS_SANDBOX_RUNTIME",
		"AEGIS_ADMIN_USER", "AEGIS_ADMIN_PASSWORD", "AEGIS_ADMIN_PASSWORD_HASH", "AEGIS_ENCRYPTION_KEY",
	}
	for _, k := range keys {
		t.Setenv(k, "")
	}
}

func TestLoadDevDefaults(t *testing.T) {
	clearAegisEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load dev defaults: %v", err)
	}
	if cfg.Env != "dev" || cfg.ListenAddr != ":8080" || cfg.InternalListenAddr != ":8081" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if cfg.ModelProvider != "openrouter" || cfg.ModelBaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("model defaults wrong: %s %s", cfg.ModelProvider, cfg.ModelBaseURL)
	}
	if cfg.RunBudgetUSD != 3.0 || cfg.MaxModelCallsPerRun != 60 || cfg.MaxQAIIterations != 2 {
		t.Errorf("budget defaults wrong: %+v", cfg)
	}
	if cfg.SandboxImage != "aegisforge/sandbox:local" || cfg.SandboxRuntime != "" {
		t.Errorf("sandbox defaults wrong: %+v", cfg)
	}
}

func TestLoadProductionRequiresSecrets(t *testing.T) {
	clearAegisEnv(t)
	t.Setenv("AEGIS_ENV", "production")
	if _, err := Load(); err == nil {
		t.Fatal("production config without secrets must fail")
	}
	t.Setenv("AEGIS_ADMIN_TOKEN", "a-strong-admin-token")
	t.Setenv("AEGIS_INTERNAL_SECRET", "a-strong-internal-secret-123")
	t.Setenv("AEGIS_WEBHOOK_SECRET", "webhook-secret")
	t.Setenv("AEGIS_MODEL_API_KEY", "sk-or-v1-test")
	// Without admin password and encryption key, production still fails.
	if _, err := Load(); err == nil {
		t.Fatal("production config without admin password / encryption key must fail")
	}
	t.Setenv("AEGIS_ADMIN_PASSWORD", "correct-horse-battery-staple")
	t.Setenv("AEGIS_ENCRYPTION_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("complete production config rejected: %v", err)
	}
	if cfg.Env != "production" || cfg.IsDev() {
		t.Errorf("env wrong: %s", cfg.Env)
	}
}

func TestLoadParsesListsAndFakeRepos(t *testing.T) {
	clearAegisEnv(t)
	t.Setenv("AEGIS_ALLOWED_REPOS", "acme/one, acme/two")
	t.Setenv("AEGIS_GITHUB_MODE", "fake")
	t.Setenv("AEGIS_FAKE_REPOS", "fixture/app=./fixtures/e2e-repo:main")
	t.Setenv("AEGIS_MODEL_PROVIDER", "fake")
	t.Setenv("AEGIS_RUN_BUDGET_USD", "1.25")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.AllowedRepos) != 2 || cfg.AllowedRepos[1] != "acme/two" {
		t.Errorf("allowed repos wrong: %v", cfg.AllowedRepos)
	}
	if len(cfg.FakeRepos) != 1 || cfg.FakeRepos[0].FullName != "fixture/app" || cfg.FakeRepos[0].Dir != "./fixtures/e2e-repo" || cfg.FakeRepos[0].DefaultBranch != "main" {
		t.Errorf("fake repos wrong: %+v", cfg.FakeRepos)
	}
	if cfg.RunBudgetUSD != 1.25 {
		t.Errorf("budget wrong: %v", cfg.RunBudgetUSD)
	}
	t.Setenv("AEGIS_MODEL_PROVIDER", "bogus")
	if _, err := Load(); err == nil {
		t.Error("unknown model provider accepted")
	}
}

func TestPermissionRank(t *testing.T) {
	order := []string{"none", "read", "triage", "write", "maintain", "admin"}
	prev := -1
	for _, p := range order {
		r := PermissionRank(p)
		if r <= prev {
			t.Errorf("rank not increasing at %s", p)
		}
		prev = r
	}
	if PermissionRank("push") != PermissionRank("write") {
		t.Error("push should equal write")
	}
}
