// Package agentclient is the Go half of the Go <-> Python agent runtime
// protocol (docs/AGENT_PROTOCOL.md). The control plane calls the Python
// runtime's /v1/invoke endpoint over the internal network and authenticates
// with the shared secret; the Python runtime calls back with a per-run
// capability token.
package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Limits bound a single agent invocation.
type Limits struct {
	MaxTurns       int `json:"max_turns"`
	MaxToolCalls   int `json:"max_tool_calls"`
	TimeoutSeconds int `json:"timeout_seconds"`
}

// InvokeRequest is the body of POST /v1/invoke.
type InvokeRequest struct {
	InvocationID    string `json:"invocation_id"`
	RunID           string `json:"run_id"`
	TaskID          string `json:"task_id"`
	Role            string `json:"role"`
	CapabilityToken string `json:"capability_token"`
	Goal            any    `json:"goal"`
	Limits          Limits `json:"limits"`
}

// Usage reports how many turns and tool calls an invocation consumed.
type Usage struct {
	Turns     int `json:"turns"`
	ToolCalls int `json:"tool_calls"`
}

// InvokeResponse is the successful response from /v1/invoke.
type InvokeResponse struct {
	Artifact json.RawMessage `json:"artifact"`
	Usage    Usage           `json:"usage"`
}

// RemoteError is a structured error returned by the agent runtime.
type RemoteError struct {
	StatusCode int
	Code       string
	Message    string
	Retryable  bool
}

func (e *RemoteError) Error() string {
	return fmt.Sprintf("agent runtime error %s (HTTP %d): %s", e.Code, e.StatusCode, e.Message)
}

// Invoker is the interface the workflow engine depends on.
type Invoker interface {
	Invoke(ctx context.Context, req InvokeRequest) (InvokeResponse, error)
}

// Client is the HTTP implementation of Invoker.
type Client struct {
	baseURL string
	secret  string
	http    *http.Client
}

// New builds a Client for the Python agent runtime.
func New(baseURL, secret string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		secret:  secret,
		http:    &http.Client{Timeout: 20 * time.Minute},
	}
}

// Invoke calls the Python runtime. Transport failures are reported as
// retryable infra errors so River backs off and retries the step.
func (c *Client) Invoke(ctx context.Context, req InvokeRequest) (InvokeResponse, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return InvokeResponse{}, fmt.Errorf("marshal invoke request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/v1/invoke", bytes.NewReader(raw))
	if err != nil {
		return InvokeResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Aegis-Invoke-Secret", c.secret)
	resp, err := c.http.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return InvokeResponse{}, ctx.Err()
		}
		return InvokeResponse{}, &RemoteError{StatusCode: 0, Code: "infra_error", Message: "agent runtime unreachable: " + err.Error(), Retryable: true}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return InvokeResponse{}, &RemoteError{StatusCode: resp.StatusCode, Code: "infra_error", Message: "read agent runtime response: " + err.Error(), Retryable: true}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var env struct {
			Error struct {
				Code      string `json:"code"`
				Message   string `json:"message"`
				Retryable bool   `json:"retryable"`
			} `json:"error"`
		}
		re := &RemoteError{StatusCode: resp.StatusCode, Code: "internal", Message: strings.TrimSpace(string(body)), Retryable: resp.StatusCode >= 500}
		if json.Unmarshal(body, &env) == nil && env.Error.Code != "" {
			re.Code = env.Error.Code
			re.Message = env.Error.Message
			re.Retryable = env.Error.Retryable
		}
		return InvokeResponse{}, re
	}
	var out InvokeResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return InvokeResponse{}, &RemoteError{StatusCode: resp.StatusCode, Code: "invalid_output", Message: "malformed agent runtime response", Retryable: true}
	}
	if len(bytes.TrimSpace(out.Artifact)) == 0 || string(bytes.TrimSpace(out.Artifact)) == "null" {
		return InvokeResponse{}, &RemoteError{StatusCode: resp.StatusCode, Code: "invalid_output", Message: "agent runtime returned an empty artifact", Retryable: true}
	}
	return out, nil
}
