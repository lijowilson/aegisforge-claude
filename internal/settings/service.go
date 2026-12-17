package settings

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/lijowilson/aegisforge-claude/internal/audit"
	"github.com/lijowilson/aegisforge-claude/internal/config"
	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

const modelSettingKey = "model"

const (
	SourceEnvironment = "environment"
	SourceDatabase    = "database"
)

var roleModels = []string{modelgateway.RoleArchitect, modelgateway.RoleDeveloper, modelgateway.RoleQA}

// ModelView is the safe, read-only representation of model settings. It never
// contains the API key.
type ModelView struct {
	Provider           string            `json:"provider"`
	BaseURL            string            `json:"base_url"`
	Models             map[string]string `json:"models"`
	APIKeyConfigured   bool              `json:"api_key_configured"`
	APIKeyLast4        string            `json:"api_key_last4,omitempty"`
	Source             string            `json:"source"`
	UpdatedAt          *time.Time        `json:"updated_at,omitempty"`
	UpdatedBy          string            `json:"updated_by,omitempty"`
	AvailableProviders []string          `json:"available_providers"`
}

// UpdateModelInput is the admin console's save request. An empty APIKey keeps
// the currently effective key (previously saved key, else environment key).
type UpdateModelInput struct {
	Provider string            `json:"provider"`
	BaseURL  string            `json:"base_url"`
	Models   map[string]string `json:"models"`
	APIKey   string            `json:"api_key"`
}

// ValidationError is returned for user-correctable input problems.
type ValidationError struct{ Msg string }

func (e *ValidationError) Error() string { return e.Msg }

// ProviderFactory builds a model provider from validated settings.
type ProviderFactory func(provider, baseURL, apiKey string) (modelgateway.Provider, error)

type encSecret struct {
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

type storedModel struct {
	Provider    string            `json:"provider"`
	BaseURL     string            `json:"base_url"`
	Models      map[string]string `json:"models"`
	APIKey      *encSecret        `json:"api_key,omitempty"`
	APIKeyLast4 string            `json:"api_key_last4,omitempty"`
}

// Service manages persisted model settings and keeps the gateway in sync.
type Service struct {
	cfg     config.Config
	store   *store.Store
	cipher  *Cipher
	gateway *modelgateway.Gateway
	factory ProviderFactory
	audit   *audit.Recorder
	log     *slog.Logger
	now     func() time.Time
}

// NewService constructs the settings service.
func NewService(cfg config.Config, st *store.Store, cp *Cipher, gw *modelgateway.Gateway, factory ProviderFactory, rec *audit.Recorder, log *slog.Logger) *Service {
	return &Service{cfg: cfg, store: st, cipher: cp, gateway: gw, factory: factory, audit: rec, log: log, now: time.Now}
}

func (s *Service) availableProviders() []string {
	out := []string{"openrouter", "openai"}
	if s.cfg.IsDev() {
		out = append(out, "fake")
	}
	return out
}

func defaultBaseURL(provider string) string {
	switch provider {
	case "openrouter":
		return "https://openrouter.ai/api/v1"
	case "openai":
		return "https://api.openai.com/v1"
	default:
		return ""
	}
}

func last4(s string) string {
	if len(s) <= 4 {
		return ""
	}
	return s[len(s)-4:]
}

func (s *Service) loadStored(ctx context.Context) (*storedModel, *store.SettingRow, error) {
	row, err := s.store.GetSetting(ctx, modelSettingKey)
	if err != nil || row == nil {
		return nil, row, err
	}
	var stored storedModel
	if err := json.Unmarshal(row.Value, &stored); err != nil {
		return nil, row, fmt.Errorf("corrupt model settings in database: %w", err)
	}
	return &stored, row, nil
}

func (s *Service) effectiveKey(stored *storedModel) (string, error) {
	if stored != nil && stored.APIKey != nil {
		nonce, nerr := base64.StdEncoding.DecodeString(stored.APIKey.Nonce)
		ct, cerr := base64.StdEncoding.DecodeString(stored.APIKey.Ciphertext)
		if nerr != nil || cerr != nil {
			return "", errors.New("stored API key is corrupt")
		}
		plain, derr := s.cipher.Decrypt(nonce, ct)
		if derr != nil {
			return "", fmt.Errorf("decrypt stored API key: %w", derr)
		}
		return string(plain), nil
	}
	return s.cfg.ModelAPIKey, nil
}

// Bootstrap loads saved model settings (if any) and applies them to the
// gateway. When nothing is saved the gateway keeps its environment config.
func (s *Service) Bootstrap(ctx context.Context) error {
	stored, _, err := s.loadStored(ctx)
	if err != nil {
		return err
	}
	if stored == nil {
		return nil
	}
	key, err := s.effectiveKey(stored)
	if err != nil {
		return err
	}
	provider, err := s.factory(stored.Provider, stored.BaseURL, key)
	if err != nil {
		return fmt.Errorf("apply stored model settings: %w", err)
	}
	s.gateway.Reconfigure(provider, stored.Models)
	s.log.Info("applied model settings from database", "provider", stored.Provider, "models", stored.Models)
	return nil
}

func (s *Service) envView() ModelView {
	models := map[string]string{
		modelgateway.RoleArchitect: s.cfg.ModelArchitect,
		modelgateway.RoleDeveloper: s.cfg.ModelDeveloper,
		modelgateway.RoleQA:        s.cfg.ModelQA,
	}
	base := s.cfg.ModelBaseURL
	if s.cfg.ModelProvider == "fake" {
		base = ""
	}
	return ModelView{
		Provider: s.cfg.ModelProvider, BaseURL: base, Models: models,
		APIKeyConfigured: s.cfg.ModelAPIKey != "", APIKeyLast4: last4(s.cfg.ModelAPIKey),
		Source: SourceEnvironment, AvailableProviders: s.availableProviders(),
	}
}

// GetModel returns the current model settings view (never the key itself).
func (s *Service) GetModel(ctx context.Context) (ModelView, error) {
	stored, row, err := s.loadStored(ctx)
	if err != nil {
		return ModelView{}, err
	}
	if stored == nil {
		return s.envView(), nil
	}
	if _, kerr := s.effectiveKey(stored); kerr != nil {
		return ModelView{}, kerr
	}
	view := ModelView{
		Provider: stored.Provider, BaseURL: stored.BaseURL, Models: stored.Models,
		APIKeyConfigured: stored.APIKey != nil || s.cfg.ModelAPIKey != "",
		APIKeyLast4:      stored.APIKeyLast4, Source: SourceDatabase,
		AvailableProviders: s.availableProviders(),
	}
	if row != nil {
		t := row.UpdatedAt
		view.UpdatedAt = &t
		view.UpdatedBy = row.UpdatedBy
	}
	if stored.APIKey == nil && s.cfg.ModelAPIKey != "" {
		view.APIKeyLast4 = last4(s.cfg.ModelAPIKey)
	}
	return view, nil
}

// UpdateModel validates, persists and applies new model settings immediately.
func (s *Service) UpdateModel(ctx context.Context, actor string, in UpdateModelInput) (ModelView, error) {
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	switch provider {
	case "openrouter", "openai":
	case "fake":
		if !s.cfg.IsDev() {
			return ModelView{}, &ValidationError{Msg: "the fake provider is only available in dev mode"}
		}
	default:
		allowed := "provider must be one of: openrouter, openai"
		if s.cfg.IsDev() {
			allowed += ", fake"
		}
		return ModelView{}, &ValidationError{Msg: allowed}
	}

	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if provider == "fake" {
		baseURL = ""
	} else {
		if baseURL == "" {
			baseURL = defaultBaseURL(provider)
		}
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return ModelView{}, &ValidationError{Msg: "base_url must be an http(s) URL"}
		}
	}

	models := map[string]string{}
	for _, role := range roleModels {
		m := strings.TrimSpace(in.Models[role])
		if m == "" {
			return ModelView{}, &ValidationError{Msg: fmt.Sprintf("model id for %s is required", role)}
		}
		if len(m) > 200 {
			return ModelView{}, &ValidationError{Msg: fmt.Sprintf("model id for %s is too long", role)}
		}
		for _, r := range m {
			if r <= 0x20 || r == 0x7f {
				return ModelView{}, &ValidationError{Msg: fmt.Sprintf("model id for %s contains whitespace or control characters", role)}
			}
		}
		models[role] = m
	}

	existing, _, err := s.loadStored(ctx)
	if err != nil {
		return ModelView{}, err
	}

	apiKey := strings.TrimSpace(in.APIKey)
	keyChanged := false
	var enc *encSecret
	apiKeyLast4 := ""
	effectiveKey := ""
	if apiKey != "" {
		if len(apiKey) < 8 {
			return ModelView{}, &ValidationError{Msg: "api_key looks too short (minimum 8 characters)"}
		}
		if len(apiKey) > 4096 {
			return ModelView{}, &ValidationError{Msg: "api_key is too long"}
		}
		nonce, ct, eerr := s.cipher.Encrypt([]byte(apiKey))
		if eerr != nil {
			return ModelView{}, fmt.Errorf("encrypt api key: %w", eerr)
		}
		enc = &encSecret{Nonce: base64.StdEncoding.EncodeToString(nonce), Ciphertext: base64.StdEncoding.EncodeToString(ct)}
		apiKeyLast4 = last4(apiKey)
		effectiveKey = apiKey
		keyChanged = true
	} else {
		key, kerr := s.effectiveKey(existing)
		if kerr != nil {
			return ModelView{}, kerr
		}
		effectiveKey = key
		if existing != nil && existing.APIKey != nil {
			enc = existing.APIKey
			apiKeyLast4 = existing.APIKeyLast4
		} else {
			apiKeyLast4 = last4(effectiveKey)
		}
	}
	if provider != "fake" && effectiveKey == "" {
		return ModelView{}, &ValidationError{Msg: "an API key is required for provider " + provider}
	}

	providerObj, err := s.factory(provider, baseURL, effectiveKey)
	if err != nil {
		return ModelView{}, &ValidationError{Msg: err.Error()}
	}

	stored := storedModel{Provider: provider, BaseURL: baseURL, Models: models, APIKey: enc, APIKeyLast4: apiKeyLast4}
	raw, err := json.Marshal(stored)
	if err != nil {
		return ModelView{}, err
	}
	if err := s.store.PutSetting(ctx, modelSettingKey, raw, actor); err != nil {
		return ModelView{}, err
	}
	s.gateway.Reconfigure(providerObj, models)
	s.audit.Record(ctx, nil, nil, actor, "settings.model_updated", map[string]any{
		"provider": provider, "base_url": baseURL, "models": models,
		"api_key_changed": keyChanged, "api_key_last4": apiKeyLast4,
	})
	return s.GetModel(ctx)
}
