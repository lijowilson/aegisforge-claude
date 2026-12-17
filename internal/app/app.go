// Package app wires every control-plane component together.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/lijowilson/aegisforge-claude/internal/adminauth"
	"github.com/lijowilson/aegisforge-claude/internal/agentclient"
	"github.com/lijowilson/aegisforge-claude/internal/api"
	"github.com/lijowilson/aegisforge-claude/internal/audit"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/github"
	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/sandbox"
	"github.com/lijowilson/aegisforge-claude/internal/settings"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
	"github.com/lijowilson/aegisforge-claude/internal/workflow"
)

// App is a fully wired control plane ready to run.
type App struct {
	Cfg        config.Config
	Store      *store.Store
	River      *river.Client[pgx.Tx]
	Server     *http.Server
	Internal   *http.Server
	Gateway    *modelgateway.Gateway
	FakeGitHub *github.FakeClient
	pool       *pgxpool.Pool
	log        *slog.Logger
}

// Build constructs the application, runs migrations and registers allowlisted
// repositories. It does not start background processing.
func Build(ctx context.Context, cfg config.Config, log *slog.Logger) (*App, error) {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	st := store.New(pool)
	if err := st.Migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}

	// GitHub client: real (App token preferred, PAT fallback) or in-memory fake.
	var ghClient github.Client
	var fakeGH *github.FakeClient
	if cfg.GitHubMode == "fake" {
		var specs []github.FakeSpec
		for _, r := range cfg.FakeRepos {
			specs = append(specs, github.FakeSpec{FullName: r.FullName, Dir: r.Dir, DefaultBranch: r.DefaultBranch})
		}
		fakeGH = github.NewFake(specs, cfg.FakeDefaultPermission)
		ghClient = fakeGH
	} else {
		var tokens github.TokenSource = github.StaticToken(cfg.GitHubToken)
		if cfg.GitHubAppID > 0 && cfg.GitHubAppInstallationID > 0 && cfg.GitHubAppPrivateKeyPath != "" {
			keyPEM, rerr := readFile(cfg.GitHubAppPrivateKeyPath)
			if rerr != nil {
				pool.Close()
				return nil, fmt.Errorf("read GitHub App private key: %w", rerr)
			}
			appTokens, terr := github.NewAppTokenSource(cfg.GitHubAppID, cfg.GitHubAppInstallationID, keyPEM, cfg.GitHubAPIBaseURL)
			if terr != nil {
				pool.Close()
				return nil, terr
			}
			tokens = appTokens
		}
		if _, serr := tokens.Token(ctx); serr != nil {
			log.Warn("GitHub token unavailable at startup", "error", serr)
		}
		ghClient = github.NewClient(cfg.GitHubAPIBaseURL, tokens)
	}

	// Register allowlisted repositories.
	for _, full := range cfg.AllowedRepos {
		if _, err := st.UpsertRepo(ctx, full, cfg.TriggerLabelDefault, "main"); err != nil {
			pool.Close()
			return nil, fmt.Errorf("register repo %s: %w", full, err)
		}
	}
	for _, r := range cfg.FakeRepos {
		if _, err := st.UpsertRepo(ctx, r.FullName, cfg.TriggerLabelDefault, r.DefaultBranch); err != nil {
			pool.Close()
			return nil, fmt.Errorf("register fake repo %s: %w", r.FullName, err)
		}
	}

	// Model gateway.
	var provider modelgateway.Provider
	var fakeProvider *modelgateway.FakeProvider
	switch cfg.ModelProvider {
	case "fake":
		fp, ferr := modelgateway.NewFakeProvider(cfg.FakeModelScriptPath)
		if ferr != nil {
			pool.Close()
			return nil, ferr
		}
		provider = fp
		fakeProvider = fp
	default:
		provider = modelgateway.NewOpenAICompatProvider(cfg.ModelProvider, cfg.ModelBaseURL, cfg.ModelAPIKey, cfg.ModelTimeout,
			"https://github.com/lijowilson/aegisforge-claude", "AegisForge")
	}
	prices, err := modelgateway.LoadPriceTable(cfg.PricingJSON)
	if err != nil {
		pool.Close()
		return nil, err
	}
	m := metrics.New()
	gateway := modelgateway.NewGateway(provider, st, m, log, prices, modelgateway.Config{
		Models: map[string]string{
			modelgateway.RoleArchitect: cfg.ModelArchitect,
			modelgateway.RoleDeveloper: cfg.ModelDeveloper,
			modelgateway.RoleQA:        cfg.ModelQA,
		},
		MaxTokens:      cfg.ModelMaxTokens,
		Timeout:        cfg.ModelTimeout,
		DailyBudgetUSD: cfg.DailyBudgetUSD,
	})

	// Sandbox + tool broker + capability tokens + audit.
	sbx := sandbox.NewDockerSandbox()
	broker := tools.NewBroker(sbx, st, m)
	tokens := policy.NewTokenManager(cfg.InternalSecret)
	recorder := audit.New(st, log)
	recordLiteral(ctx, st, log, "app.booting", map[string]any{
		"github_mode": cfg.GitHubMode, "model_provider": cfg.ModelProvider, "sandbox_runtime": cfg.SandboxRuntime,
		"env": cfg.Env,
	})
	invoker := agentclient.New(cfg.AgentRuntimeURL, cfg.InternalSecret)
	engine := workflow.NewEngine(cfg, st, ghClient, invoker, sbx, tokens, recorder, m, log)

	// Runtime-editable model settings (admin console). Secrets are encrypted
	// at rest with AES-256-GCM; production requires AEGIS_ENCRYPTION_KEY.
	var encKey []byte
	if cfg.EncryptionKey != "" {
		k, kerr := settings.ParseEncryptionKey(cfg.EncryptionKey)
		if kerr != nil {
			pool.Close()
			return nil, fmt.Errorf("AEGIS_ENCRYPTION_KEY: %w", kerr)
		}
		encKey = k
	} else {
		if !cfg.IsDev() {
			pool.Close()
			return nil, errors.New("AEGIS_ENCRYPTION_KEY is required outside dev")
		}
		encKey = settings.DeriveDevKey(cfg.InternalSecret)
	}
	cipher, err := settings.NewCipher(encKey)
	if err != nil {
		pool.Close()
		return nil, err
	}
	providerFactory := func(name, baseURL, apiKey string) (modelgateway.Provider, error) {
		switch name {
		case "fake":
			if fakeProvider == nil {
				return nil, errors.New("the fake model provider is not enabled on this server")
			}
			return fakeProvider, nil
		case "openrouter", "openai":
			if baseURL == "" {
				if name == "openrouter" {
					baseURL = "https://openrouter.ai/api/v1"
				} else {
					baseURL = "https://api.openai.com/v1"
				}
			}
			return modelgateway.NewOpenAICompatProvider(name, baseURL, apiKey, cfg.ModelTimeout,
				"https://github.com/lijowilson/aegisforge-claude", "AegisForge"), nil
		default:
			return nil, fmt.Errorf("unsupported model provider %q", name)
		}
	}
	settingsSvc := settings.NewService(cfg, st, cipher, gateway, providerFactory, recorder, log)
	if err := settingsSvc.Bootstrap(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("apply stored model settings: %w", err)
	}
	adminAuth, err := adminauth.New(adminauth.Options{
		Username: cfg.AdminUser, Password: cfg.AdminPassword, PasswordHash: cfg.AdminPasswordHash,
		SessionTTL: cfg.SessionTTL, IdleTimeout: cfg.SessionIdleTimeout,
		MaxAttempts: cfg.LoginMaxAttempts, Window: cfg.LoginWindow,
	}, st)
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("admin auth: %w", err)
	}

	workers := river.NewWorkers()
	river.AddWorker(workers, &workflow.RunWorker{Engine: engine})
	riverClient, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues: map[string]river.QueueConfig{
			workflow.QueueRuns: {MaxWorkers: max(cfg.MaxConcurrentRuns, 1)},
		},
		Workers: workers,
	})
	if err != nil {
		pool.Close()
		return nil, fmt.Errorf("create river client: %w", err)
	}
	engine.SetRiver(riverClient)

	apiServer := api.NewServer(cfg, st, engine, broker, gateway, ghClient, fakeGH, tokens, adminAuth, settingsSvc, m, log)
	public := &http.Server{Addr: cfg.ListenAddr, Handler: apiServer.PublicHandler(), ReadHeaderTimeout: 10 * time.Second}
	internal := &http.Server{Addr: cfg.InternalListenAddr, Handler: apiServer.InternalHandler(), ReadHeaderTimeout: 10 * time.Second}
	return &App{Cfg: cfg, Store: st, River: riverClient, Server: public, Internal: internal, Gateway: gateway, FakeGitHub: fakeGH, pool: pool, log: log}, nil
}

func recordLiteral(ctx context.Context, st *store.Store, log *slog.Logger, action string, payload map[string]any) {
	rec := audit.New(st, log)
	rec.Record(ctx, nil, nil, "system", action, payload)
}

// Run starts River and both HTTP servers and blocks until ctx is cancelled or
// a server fails, then shuts everything down gracefully.
func (a *App) Run(ctx context.Context) error {
	if err := a.River.Start(ctx); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	errCh := make(chan error, 2)
	go func() {
		a.log.Info("public api listening", "addr", a.Cfg.ListenAddr)
		if err := a.Server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("public server: %w", err)
		}
	}()
	go func() {
		a.log.Info("internal agent api listening", "addr", a.Cfg.InternalListenAddr)
		if err := a.Internal.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("internal server: %w", err)
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
	}
	a.log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	_ = a.Server.Shutdown(shutdownCtx)
	_ = a.Internal.Shutdown(shutdownCtx)
	if err := a.River.Stop(shutdownCtx); err != nil {
		a.log.Warn("river stop", "error", err)
	}
	a.pool.Close()
	return runErr
}

// Close releases the database pool (for tests that build an App without Run).
func (a *App) Close() {
	if a.pool != nil {
		a.pool.Close()
	}
}
