// Package modelgateway is the single egress point for LLM traffic. It owns
// provider credentials, translates the canonical tool-calling protocol to
// OpenAI-compatible chat completions (OpenRouter or any compatible endpoint),
// enforces per-run and daily budgets, retries transient provider failures and
// records every call for cost accounting.
package modelgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Roles.
const (
	RoleArchitect = "architect"
	RoleDeveloper = "developer"
	RoleQA        = "qa"
)

// Message is a canonical chat message exchanged with the agent runtime.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolCall is a model-requested tool invocation. Arguments is always a JSON
// object (never a string).
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolSpec describes a tool offered to the model.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// CompletionRequest is the canonical, provider-neutral request.
type CompletionRequest struct {
	Messages []Message  `json:"messages"`
	Tools    []ToolSpec `json:"tools"`
}

// Usage is token and cost accounting for one completion.
type Usage struct {
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

// CompletionResponse is the canonical response.
type CompletionResponse struct {
	ID           string  `json:"id"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
	Usage        Usage   `json:"usage"`
}

// Provider is implemented by each model backend.
type Provider interface {
	Name() string
	Complete(ctx context.Context, model string, req CompletionRequest, maxTokens int) (CompletionResponse, error)
}

// ProviderError is a structured upstream failure.
type ProviderError struct {
	StatusCode int
	Message    string
	Retryable  bool
	RetryAfter int // seconds requested by the provider, 0 when absent
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("model provider error (status %d): %s", e.StatusCode, e.Message)
}

// ErrModelUnavailable means retries were exhausted or the provider is down.
var ErrModelUnavailable = errors.New("model provider unavailable")

// ErrBudgetExhausted mirrors store.ErrBudgetExhausted for handler mapping.
var ErrBudgetExhausted = errors.New("budget exhausted")

// Pricing is USD per million tokens.
type Pricing struct {
	InputPerMTok  float64 `json:"input"`
	OutputPerMTok float64 `json:"output"`
}
