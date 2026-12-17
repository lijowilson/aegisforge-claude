package modelgateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPricing(t *testing.T) {
	pt, err := LoadPriceTable("")
	if err != nil {
		t.Fatal(err)
	}
	if c := pt.Cost("anthropic/claude-opus-5-5", 1_000_000, 0); c != 4.0 {
		t.Errorf("opus input cost = %v, want 4.0", c)
	}
	if c := pt.Cost("anthropic/claude-sonnet-5-5", 0, 1_000_000); c != 10.0 {
		t.Errorf("sonnet output cost = %v, want 10.0", c)
	}
	// Unknown models use the conservative fallback (10 / 50).
	if c := pt.Cost("mystery/model", 1_000_000, 1_000_000); c != 60.0 {
		t.Errorf("fallback cost = %v, want 60.0", c)
	}
	pt2, err := LoadPriceTable(`{"anthropic/claude-opus-5-5":{"input":1.0,"output":2.0},"custom/m":{"input":0.5,"output":1.5}}`)
	if err != nil {
		t.Fatal(err)
	}
	if c := pt2.Cost("anthropic/claude-opus-5-5", 1_000_000, 1_000_000); c != 3.0 {
		t.Errorf("override cost = %v, want 3.0", c)
	}
	if c := pt2.Cost("custom/m", 2_000_000, 0); c != 1.0 {
		t.Errorf("custom cost = %v, want 1.0", c)
	}
	if _, err := LoadPriceTable(`{"x":{"input":-1,"output":1}}`); err == nil {
		t.Error("negative pricing accepted")
	}
}

func TestOpenAICompatRequestAndResponseTranslation(t *testing.T) {
	var gotBody map[string]any
	var gotAuth, gotTitle string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		gotTitle = r.Header.Get("X-Title")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, `{
			"id":"gen-1",
			"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"thinking...","tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"calc/calc.go\"}"}},
				{"id":"call_2","type":"function","function":{"name":"write_file","arguments":"not-json"}}
			]}}],
			"usage":{"prompt_tokens":120,"completion_tokens":30,"cost":0.0042}
		}`)
	}))
	defer srv.Close()
	p := NewOpenAICompatProvider("openrouter", srv.URL, "sk-test", 5*time.Second, "https://example.test", "AegisForge")
	req := CompletionRequest{
		Messages: []Message{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: "", ToolCalls: []ToolCall{{ID: "call_0", Name: "list_files", Arguments: json.RawMessage(`{"path":"."}`)}}},
			{Role: "tool", ToolCallID: "call_0", Name: "list_files", Content: "a.go"},
		},
		Tools: []ToolSpec{{Name: "read_file", Description: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
	}
	resp, err := p.Complete(context.Background(), "anthropic/claude-sonnet-5-5", req, 4096)
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if gotAuth != "Bearer sk-test" || gotTitle != "AegisForge" {
		t.Errorf("headers wrong: %q %q", gotAuth, gotTitle)
	}
	if gotBody["model"] != "anthropic/claude-sonnet-5-5" || gotBody["max_tokens"].(float64) != 4096 {
		t.Errorf("body model/max_tokens wrong: %v", gotBody)
	}
	if _, ok := gotBody["usage"]; !ok {
		t.Error("openrouter usage.include flag missing")
	}
	msgs := gotBody["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("expected 4 messages, got %d", len(msgs))
	}
	asst := msgs[2].(map[string]any)
	tcs := asst["tool_calls"].([]any)
	fn := tcs[0].(map[string]any)["function"].(map[string]any)
	if fn["arguments"] != `{"path":"."}` || fn["name"] != "list_files" {
		t.Errorf("assistant tool_call not encoded as function arguments string: %v", fn)
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "call_0" {
		t.Errorf("tool message wrong: %v", toolMsg)
	}
	tools := gotBody["tools"].([]any)
	if len(tools) != 1 || gotBody["tool_choice"] != "auto" {
		t.Errorf("tools array wrong: %v", gotBody["tools"])
	}

	if resp.ID != "gen-1" || resp.FinishReason != "tool_calls" {
		t.Errorf("resp meta wrong: %+v", resp)
	}
	if len(resp.Message.ToolCalls) != 2 {
		t.Fatalf("expected 2 tool calls: %+v", resp.Message)
	}
	if resp.Message.ToolCalls[0].Name != "read_file" || string(resp.Message.ToolCalls[0].Arguments) != `{"path":"calc/calc.go"}` {
		t.Errorf("tool call 1 wrong: %+v", resp.Message.ToolCalls[0])
	}
	// Invalid JSON arguments degrade to an empty object rather than crashing.
	if string(resp.Message.ToolCalls[1].Arguments) != "{}" {
		t.Errorf("bad arguments should become {}, got %s", resp.Message.ToolCalls[1].Arguments)
	}
	if resp.Usage.PromptTokens != 120 || resp.Usage.CompletionTokens != 30 || resp.Usage.CostUSD != 0.0042 {
		t.Errorf("usage wrong: %+v", resp.Usage)
	}
}

func TestOpenAICompatErrors(t *testing.T) {
	cases := []struct {
		status    int
		retryable bool
	}{
		{429, true}, {500, true}, {503, true}, {400, false}, {401, false}, {403, false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, `{"error":{"message":"boom"}}`)
		}))
		p := NewOpenAICompatProvider("openrouter", srv.URL, "k", 5*time.Second, "", "")
		_, err := p.Complete(context.Background(), "m", CompletionRequest{Messages: []Message{{Role: "user", Content: "x"}}}, 10)
		srv.Close()
		var pe *ProviderError
		if !errors.As(err, &pe) {
			t.Fatalf("status %d: expected ProviderError, got %v", tc.status, err)
		}
		if pe.StatusCode != tc.status || pe.Retryable != tc.retryable || pe.Message != "boom" {
			t.Errorf("status %d: got %+v", tc.status, pe)
		}
	}
}

func TestFakeProviderScript(t *testing.T) {
	script := map[string][]FakeTurn{
		"architect": {
			{ToolCalls: []FakeToolCall{{Name: "list_files", Arguments: json.RawMessage(`{"path":"."}`)}}},
			{ToolCalls: []FakeToolCall{{Name: "submit_result", Arguments: json.RawMessage(`{"summary":"s"}`)}}},
		},
	}
	p := NewFakeProviderFromScript(script)
	sys := func(role string) []Message {
		return []Message{{Role: "system", Content: "AEGIS_ROLE: " + role + "\nYou are..."}, {Role: "user", Content: "go"}}
	}
	r1, err := p.Complete(context.Background(), "", CompletionRequest{Messages: sys("architect")}, 100)
	if err != nil || len(r1.Message.ToolCalls) != 1 || r1.Message.ToolCalls[0].Name != "list_files" || r1.FinishReason != "tool_calls" {
		t.Fatalf("turn 1 wrong: %+v %v", r1, err)
	}
	// Subsequent turn keeps the same conversation (more than 2 messages).
	conv := append(sys("architect"), Message{Role: "assistant", Content: "", ToolCalls: r1.Message.ToolCalls}, Message{Role: "tool", ToolCallID: r1.Message.ToolCalls[0].ID, Content: "ok"})
	r2, err := p.Complete(context.Background(), "", CompletionRequest{Messages: conv}, 100)
	if err != nil || len(r2.Message.ToolCalls) != 1 || r2.Message.ToolCalls[0].Name != "submit_result" {
		t.Fatalf("turn 2 wrong: %+v %v", r2, err)
	}
	// A new invocation (2 messages again) resets the script to turn 1.
	r3, _ := p.Complete(context.Background(), "", CompletionRequest{Messages: sys("architect")}, 100)
	if len(r3.Message.ToolCalls) != 1 || r3.Message.ToolCalls[0].Name != "list_files" {
		t.Fatalf("counter did not reset for new invocation: %+v", r3)
	}
	// Exhausted scripts return a text message, not an error.
	empty := NewFakeProviderFromScript(map[string][]FakeTurn{})
	r4, err := empty.Complete(context.Background(), "", CompletionRequest{Messages: sys("qa")}, 100)
	if err != nil || r4.Message.Content == "" || len(r4.Message.ToolCalls) != 0 {
		t.Errorf("exhausted script response unexpected: %+v %v", r4, err)
	}
}

func TestValidateRequest(t *testing.T) {
	if err := ValidateRequest(CompletionRequest{}); err == nil {
		t.Error("empty messages must fail")
	}
	if err := ValidateRequest(CompletionRequest{Messages: []Message{{Role: "hacker", Content: "x"}}}); err == nil {
		t.Error("unknown role must fail")
	}
	ok := CompletionRequest{Messages: []Message{{Role: "user", Content: "hi"}}, Tools: []ToolSpec{{Name: "read_file", Parameters: json.RawMessage(`{}`)}}}
	if err := ValidateRequest(ok); err != nil {
		t.Errorf("valid request rejected: %v", err)
	}
}
