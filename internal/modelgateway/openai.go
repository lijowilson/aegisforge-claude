package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// OpenAICompatProvider speaks the OpenAI chat-completions protocol with
// function tools. OpenRouter (https://openrouter.ai/api/v1) is the default
// deployment target.
type OpenAICompatProvider struct {
	name             string
	baseURL          string
	apiKey           string
	http             *http.Client
	includeUsageCost bool
	referer          string
	appTitle         string
}

// NewOpenAICompatProvider builds a provider. name is "openrouter" or "openai".
func NewOpenAICompatProvider(name, baseURL, apiKey string, timeout time.Duration, referer, appTitle string) *OpenAICompatProvider {
	return &OpenAICompatProvider{
		name:             name,
		baseURL:          strings.TrimRight(baseURL, "/"),
		apiKey:           apiKey,
		http:             &http.Client{Timeout: timeout},
		includeUsageCost: name == "openrouter",
		referer:          referer,
		appTitle:         appTitle,
	}
}

// Name implements Provider.
func (p *OpenAICompatProvider) Name() string { return p.name }

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    *string       `json:"content"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type oaiToolCall struct {
	ID       string      `json:"id"`
	Type     string      `json:"type"`
	Function oaiFunction `json:"function"`
}

type oaiFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type oaiTool struct {
	Type     string         `json:"type"`
	Function oaiToolDefBody `json:"function"`
}

type oaiToolDefBody struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Complete translates the canonical request to chat completions and back.
func (p *OpenAICompatProvider) Complete(ctx context.Context, model string, req CompletionRequest, maxTokens int) (CompletionResponse, error) {
	msgs := make([]oaiMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		om := oaiMessage{Role: m.Role, ToolCallID: m.ToolCallID}
		content := m.Content
		om.Content = &content
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			for _, tc := range m.ToolCalls {
				args := string(tc.Arguments)
				if args == "" {
					args = "{}"
				}
				om.ToolCalls = append(om.ToolCalls, oaiToolCall{
					ID: tc.ID, Type: "function",
					Function: oaiFunction{Name: tc.Name, Arguments: args},
				})
			}
		}
		if m.Role == "tool" && om.Content == nil {
			empty := ""
			om.Content = &empty
		}
		msgs = append(msgs, om)
	}
	tools := make([]oaiTool, 0, len(req.Tools))
	for _, t := range req.Tools {
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		tools = append(tools, oaiTool{Type: "function", Function: oaiToolDefBody{Name: t.Name, Description: t.Description, Parameters: params}})
	}
	body := map[string]any{
		"model":      model,
		"messages":   msgs,
		"max_tokens": maxTokens,
	}
	if len(tools) > 0 {
		body["tools"] = tools
		body["tool_choice"] = "auto"
	}
	if p.includeUsageCost {
		body["usage"] = map[string]any{"include": true}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return CompletionResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return CompletionResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	if p.referer != "" {
		httpReq.Header.Set("HTTP-Referer", p.referer)
	}
	if p.appTitle != "" {
		httpReq.Header.Set("X-Title", p.appTitle)
	}
	resp, err := p.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return CompletionResponse{}, ctx.Err()
		}
		return CompletionResponse{}, &ProviderError{StatusCode: 0, Message: err.Error(), Retryable: true}
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return CompletionResponse{}, &ProviderError{StatusCode: resp.StatusCode, Message: "read response: " + err.Error(), Retryable: true}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		pe := &ProviderError{StatusCode: resp.StatusCode, Message: extractErrorMessage(respBytes)}
		if ra := resp.Header.Get("Retry-After"); ra != "" {
			if secs, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && secs > 0 {
				pe.RetryAfter = secs
			}
		}
		pe.Retryable = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout
		return CompletionResponse{}, pe
	}
	var parsed struct {
		ID      string `json:"id"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role      string  `json:"role"`
				Content   *string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64   `json:"prompt_tokens"`
			CompletionTokens int64   `json:"completion_tokens"`
			Cost             float64 `json:"cost"`
		} `json:"usage"`
		Error *struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return CompletionResponse{}, &ProviderError{StatusCode: resp.StatusCode, Message: "malformed provider response", Retryable: true}
	}
	if parsed.Error != nil && parsed.Error.Message != "" && len(parsed.Choices) == 0 {
		return CompletionResponse{}, &ProviderError{StatusCode: resp.StatusCode, Message: parsed.Error.Message, Retryable: false}
	}
	if len(parsed.Choices) == 0 {
		return CompletionResponse{}, &ProviderError{StatusCode: resp.StatusCode, Message: "provider returned no choices", Retryable: true}
	}
	ch := parsed.Choices[0]
	out := CompletionResponse{ID: parsed.ID, FinishReason: ch.FinishReason}
	out.Message.Role = "assistant"
	if ch.Message.Content != nil {
		out.Message.Content = *ch.Message.Content
	}
	for _, tc := range ch.Message.ToolCalls {
		args := json.RawMessage(`{}`)
		trimmed := strings.TrimSpace(tc.Function.Arguments)
		if trimmed != "" && json.Valid([]byte(trimmed)) {
			var obj map[string]any
			if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
				args = json.RawMessage(trimmed)
			}
		}
		name := tc.Function.Name
		out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{ID: tc.ID, Name: name, Arguments: args})
	}
	if len(out.Message.ToolCalls) > 0 && out.FinishReason == "" {
		out.FinishReason = "tool_calls"
	}
	if out.FinishReason == "" {
		out.FinishReason = "stop"
	}
	out.Usage.PromptTokens = parsed.Usage.PromptTokens
	out.Usage.CompletionTokens = parsed.Usage.CompletionTokens
	out.Usage.CostUSD = parsed.Usage.Cost
	return out, nil
}

func extractErrorMessage(raw []byte) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil {
		if env.Error.Message != "" {
			return env.Error.Message
		}
		if env.Message != "" {
			return env.Message
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300]
	}
	if s == "" {
		s = "empty error response"
	}
	return s
}
