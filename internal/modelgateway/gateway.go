package modelgateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/metrics"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/store"
)

// Config configures the gateway.
type Config struct {
	Models         map[string]string // role -> model id
	MaxTokens      int
	Timeout        time.Duration
	DailyBudgetUSD float64
	MaxAttempts    int
	BackoffBase    time.Duration
}

// Gateway enforces budgets and executes provider calls with retries.
// The provider and per-role models can be swapped at runtime by the admin
// console, so access is guarded by mu.
type Gateway struct {
	mu       sync.RWMutex
	provider Provider
	store    *store.Store
	metrics  *metrics.Metrics
	log      *slog.Logger
	prices   *PriceTable
	cfg      Config
	now      func() time.Time
}

// NewGateway builds a Gateway.
func NewGateway(provider Provider, st *store.Store, m *metrics.Metrics, log *slog.Logger, prices *PriceTable, cfg Config) *Gateway {
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 8192
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 180 * time.Second
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.BackoffBase <= 0 {
		cfg.BackoffBase = 700 * time.Millisecond
	}
	return &Gateway{provider: provider, store: st, metrics: m, log: log, prices: prices, cfg: cfg, now: time.Now}
}

// ProviderName returns the configured provider's name.
func (g *Gateway) ProviderName() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.provider.Name()
}

// ModelForRole returns the configured model id for an agent role.
func (g *Gateway) ModelForRole(role string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.modelForRoleLocked(role)
}

func (g *Gateway) modelForRoleLocked(role string) string {
	if m, ok := g.cfg.Models[role]; ok && m != "" {
		return m
	}
	return ""
}

// Reconfigure atomically swaps the provider and the per-role model map. It is
// called by the settings service when an administrator saves model settings;
// in-flight calls keep using the provider they started with.
func (g *Gateway) Reconfigure(provider Provider, models map[string]string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if provider != nil {
		g.provider = provider
	}
	if len(models) > 0 {
		next := make(map[string]string, len(models))
		for k, v := range models {
			next[k] = v
		}
		g.cfg.Models = next
	}
}

// ValidateRequest performs cheap structural validation of untrusted agent
// runtime input before it reaches a provider.
func ValidateRequest(req CompletionRequest) error {
	if len(req.Messages) == 0 {
		return errors.New("messages must not be empty")
	}
	if len(req.Messages) > 200 {
		return errors.New("too many messages (max 200)")
	}
	total := 0
	for i, m := range req.Messages {
		switch m.Role {
		case "system", "user", "assistant", "tool":
		default:
			return fmt.Errorf("messages[%d]: unsupported role %q", i, m.Role)
		}
		if len(m.Content) > 1<<20 {
			return fmt.Errorf("messages[%d]: content exceeds 1 MiB", i)
		}
		total += len(m.Content)
		for _, tc := range m.ToolCalls {
			if len(tc.Name) > 64 || strings.TrimSpace(tc.Name) == "" {
				return fmt.Errorf("messages[%d]: invalid tool call name", i)
			}
			if len(tc.Arguments) > 1<<20 {
				return fmt.Errorf("messages[%d]: tool call arguments too large", i)
			}
		}
	}
	if total > 4<<20 {
		return errors.New("conversation exceeds 4 MiB")
	}
	if len(req.Tools) > 32 {
		return errors.New("too many tools (max 32)")
	}
	for i, t := range req.Tools {
		if strings.TrimSpace(t.Name) == "" || len(t.Name) > 64 {
			return fmt.Errorf("tools[%d]: invalid name", i)
		}
		if len(t.Parameters) > 64<<10 {
			return fmt.Errorf("tools[%d]: parameters schema too large", i)
		}
	}
	return nil
}

// Complete authorises the call against budgets, calls the provider with
// bounded retries, charges the run and records the call.
func (g *Gateway) Complete(ctx context.Context, runID uuid.UUID, role string, req CompletionRequest) (CompletionResponse, error) {
	if err := ValidateRequest(req); err != nil {
		return CompletionResponse{}, &RequestError{Message: err.Error()}
	}
	g.mu.RLock()
	provider := g.provider
	model := g.modelForRoleLocked(role)
	g.mu.RUnlock()
	if model == "" {
		return CompletionResponse{}, &RequestError{Message: fmt.Sprintf("no model configured for role %q", role)}
	}
	if err := g.store.AuthorizeModelCall(ctx, runID, g.cfg.DailyBudgetUSD); err != nil {
		if errors.Is(err, store.ErrBudgetExhausted) {
			return CompletionResponse{}, fmt.Errorf("%w: %v", ErrBudgetExhausted, err)
		}
		return CompletionResponse{}, err
	}

	var lastErr error
	for attempt := 1; attempt <= g.cfg.MaxAttempts; attempt++ {
		start := g.now()
		attemptCtx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
		resp, err := provider.Complete(attemptCtx, model, req, g.cfg.MaxTokens)
		cancel()
		if err == nil {
			return g.charge(ctx, runID, role, provider.Name(), model, resp, time.Since(start))
		}
		if ctx.Err() != nil {
			return CompletionResponse{}, ctx.Err()
		}
		var pe *ProviderError
		if errors.As(err, &pe) {
			lastErr = pe
			if !pe.Retryable || attempt == g.cfg.MaxAttempts {
				if pe.Retryable {
					break
				}
				return CompletionResponse{}, pe
			}
			delay := g.cfg.BackoffBase * time.Duration(1<<(attempt-1))
			if pe.RetryAfter > 0 {
				delay = time.Duration(pe.RetryAfter) * time.Second
				if delay > 30*time.Second {
					delay = 30 * time.Second
				}
			} else {
				delay += time.Duration(rand.Int63n(int64(250 * time.Millisecond)))
			}
			g.log.Warn("model provider transient error, retrying",
				"provider", provider.Name(), "model", model, "attempt", attempt, "status", pe.StatusCode, "retry_in", delay.String())
			select {
			case <-ctx.Done():
				return CompletionResponse{}, ctx.Err()
			case <-time.After(delay):
			}
			continue
		}
		// Unknown transport-level errors are treated as transient.
		lastErr = err
		if attempt == g.cfg.MaxAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return CompletionResponse{}, ctx.Err()
		case <-time.After(g.cfg.BackoffBase * time.Duration(1<<(attempt-1))):
		}
	}
	return CompletionResponse{}, fmt.Errorf("%w: %v", ErrModelUnavailable, lastErr)
}

func (g *Gateway) charge(ctx context.Context, runID uuid.UUID, role, providerName, model string, resp CompletionResponse, dur time.Duration) (CompletionResponse, error) {
	cost := resp.Usage.CostUSD
	if cost <= 0 {
		cost = g.prices.Cost(model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens)
	}
	if cost < 0 {
		cost = 0
	}
	resp.Usage.CostUSD = cost
	rec := store.ModelCallRecord{
		RunID: runID, Role: role, Provider: providerName, Model: model, RequestID: resp.ID,
		PromptTokens: resp.Usage.PromptTokens, CompletionTokens: resp.Usage.CompletionTokens,
		CostUSD: cost, DurationMS: int(dur.Milliseconds()), FinishReason: resp.FinishReason,
	}
	// Accounting must land even if the run context is being cancelled.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := g.store.RecordModelCall(cctx, rec); err != nil {
		g.log.Error("failed to record model call", "run_id", runID, "error", err)
		return CompletionResponse{}, fmt.Errorf("record model call: %w", err)
	}
	if g.metrics != nil {
		g.metrics.ModelCalls.Add(1)
		g.metrics.AddCost(cost)
	}
	return resp, nil
}

// RequestError marks a malformed request from the agent runtime.
type RequestError struct{ Message string }

func (e *RequestError) Error() string { return e.Message }

// RedactProviderMessage sanitises error text before it leaves the control plane.
func RedactProviderMessage(s string) string { return policy.Redact(s) }
