package modelgateway

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
)

// FakeTurn is one scripted assistant turn for the fake provider.
type FakeTurn struct {
	Content      string         `json:"content,omitempty"`
	ToolCalls    []FakeToolCall `json:"tool_calls,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
}

// FakeToolCall is a scripted tool call. Arguments is a JSON object.
type FakeToolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// FakeProvider deterministically replays a scripted conversation per agent
// role. It is used by the E2E demo and integration tests; it costs nothing and
// never touches the network.
//
// The script is keyed by role and detected from the first line of the system
// prompt ("AEGIS_ROLE: architect"). The per-role counter resets whenever a new
// invocation starts (identified by a two-message conversation: system+user).
type FakeProvider struct {
	mu       sync.Mutex
	script   map[string][]FakeTurn
	counters map[string]int
	requests int
}

// NewFakeProvider loads a script from a JSON file path or inline JSON string.
// An empty spec yields an empty script.
func NewFakeProvider(spec string) (*FakeProvider, error) {
	p := &FakeProvider{script: map[string][]FakeTurn{}, counters: map[string]int{}}
	if strings.TrimSpace(spec) == "" {
		return p, nil
	}
	var raw []byte
	if looksLikeJSON(spec) {
		raw = []byte(spec)
	} else {
		data, err := os.ReadFile(spec)
		if err != nil {
			return nil, fmt.Errorf("read fake model script: %w", err)
		}
		raw = data
	}
	if err := json.Unmarshal(raw, &p.script); err != nil {
		return nil, fmt.Errorf("parse fake model script: %w", err)
	}
	return p, nil
}

// NewFakeProviderFromScript builds a provider from an in-memory script.
func NewFakeProviderFromScript(script map[string][]FakeTurn) *FakeProvider {
	if script == nil {
		script = map[string][]FakeTurn{}
	}
	return &FakeProvider{script: script, counters: map[string]int{}}
}

func looksLikeJSON(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "{")
}

// Name implements Provider.
func (p *FakeProvider) Name() string { return "fake" }

var roleLineRe = regexp.MustCompile(`(?m)^AEGIS_ROLE:\s*([a-z]+)\s*$`)

// RoleFromMessages extracts the role marker the Python runtime puts at the
// start of every system prompt.
func RoleFromMessages(msgs []Message) string {
	for _, m := range msgs {
		if m.Role == "system" {
			if match := roleLineRe.FindStringSubmatch(m.Content); len(match) == 2 {
				return match[1]
			}
			break
		}
	}
	return "unknown"
}

// Complete implements Provider by replaying the next scripted turn.
func (p *FakeProvider) Complete(_ context.Context, _ string, req CompletionRequest, _ int) (CompletionResponse, error) {
	role := RoleFromMessages(req.Messages)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(req.Messages) <= 2 {
		// A fresh invocation always starts with [system, user].
		p.counters[role] = 0
	}
	p.requests++
	idx := p.counters[role]
	p.counters[role] = idx + 1
	turns := p.script[role]
	resp := CompletionResponse{
		ID:           fmt.Sprintf("fake-%s-%d", role, p.requests),
		FinishReason: "stop",
	}
	resp.Message.Role = "assistant"
	if idx >= len(turns) {
		resp.Message.Content = fmt.Sprintf("FakeProvider script exhausted for role %q after %d turns.", role, len(turns))
		return resp, nil
	}
	turn := turns[idx]
	resp.Message.Content = turn.Content
	if turn.FinishReason != "" {
		resp.FinishReason = turn.FinishReason
	}
	for i, tc := range turn.ToolCalls {
		args := tc.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		resp.Message.ToolCalls = append(resp.Message.ToolCalls, ToolCall{
			ID:        fmt.Sprintf("call_fake_%s_%d_%d", role, idx, i),
			Name:      tc.Name,
			Arguments: args,
		})
	}
	if len(resp.Message.ToolCalls) > 0 && turn.FinishReason == "" {
		resp.FinishReason = "tool_calls"
	}
	// Deterministic pseudo-usage so budget/accounting paths are exercised.
	tokens := int64(0)
	for _, m := range req.Messages {
		tokens += int64(len(m.Content))/4 + 8
	}
	resp.Usage.PromptTokens = tokens + 25
	resp.Usage.CompletionTokens = int64(12 + 10*len(resp.Message.ToolCalls) + len(resp.Message.Content)/4)
	resp.Usage.CostUSD = 0
	return resp, nil
}
