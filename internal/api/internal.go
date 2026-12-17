package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/lijowilson/aegisforge-claude/internal/modelgateway"
	"github.com/lijowilson/aegisforge-claude/internal/policy"
	"github.com/lijowilson/aegisforge-claude/internal/store"
	"github.com/lijowilson/aegisforge-claude/internal/tools"
)

type apiErrorBody struct {
	Error apiError `json:"error"`
}

type apiError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

func writeAPIError(w http.ResponseWriter, status int, code, msg string, retryable bool) {
	writeJSON(w, status, apiErrorBody{Error: apiError{Code: code, Message: policy.Redact(msg), Retryable: retryable}})
}

// authCapability verifies the bearer capability token, checks it against the
// store (revocation, expiry, active run), and enforces that the {runID} path
// parameter matches the signed run id.
func (s *Server) authCapability(w http.ResponseWriter, r *http.Request) (policy.Claims, *store.Run, *store.Task, bool) {
	tok := bearerToken(r)
	if tok == "" {
		writeAPIError(w, http.StatusUnauthorized, "capability_invalid", "missing capability token", false)
		return policy.Claims{}, nil, nil, false
	}
	claims, err := s.tokens.Verify(tok)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "capability token rejected", false)
		return policy.Claims{}, nil, nil, false
	}
	runID, err := uuid.Parse(r.PathValue("runID"))
	if err != nil || runID.String() != claims.RunID {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "capability token is not valid for this run", false)
		return policy.Claims{}, nil, nil, false
	}
	ok, err := s.store.CheckRunToken(r.Context(), claims.Nonce, runID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", "capability check failed", true)
		return policy.Claims{}, nil, nil, false
	}
	if !ok {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "capability token is revoked, expired or the run is not active", false)
		return policy.Claims{}, nil, nil, false
	}
	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "run is not available", false)
		return policy.Claims{}, nil, nil, false
	}
	if run.Status != store.RunRunning && run.Status != store.RunQueued {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "run is not active", false)
		return policy.Claims{}, nil, nil, false
	}
	task, err := s.store.GetTask(r.Context(), run.TaskID)
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal", "task lookup failed", true)
		return policy.Claims{}, nil, nil, false
	}
	return claims, run, task, true
}

type modelCompleteBody struct {
	Role     string                  `json:"role"`
	Messages []modelgateway.Message  `json:"messages"`
	Tools    []modelgateway.ToolSpec `json:"tools"`
}

// handleModelComplete is the only path from an agent to an LLM.
func (s *Server) handleModelComplete(w http.ResponseWriter, r *http.Request) {
	claims, run, _, ok := s.authCapability(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "failed to read body", false)
		return
	}
	var body modelCompleteBody
	if err := json.Unmarshal(raw, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body", false)
		return
	}
	if body.Role != claims.Role {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "capability token is bound to a different role", false)
		return
	}
	switch body.Role {
	case modelgateway.RoleArchitect, modelgateway.RoleDeveloper, modelgateway.RoleQA:
	default:
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "unknown role", false)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Minute)
	defer cancel()
	resp, err := s.gateway.Complete(ctx, run.ID, body.Role, modelgateway.CompletionRequest{Messages: body.Messages, Tools: body.Tools})
	if err != nil {
		s.mapGatewayError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) mapGatewayError(w http.ResponseWriter, err error) {
	var reqErr *modelgateway.RequestError
	var provErr *modelgateway.ProviderError
	switch {
	case errors.As(err, &reqErr):
		writeAPIError(w, http.StatusBadRequest, "invalid_request", reqErr.Message, false)
	case errors.Is(err, modelgateway.ErrBudgetExhausted), errors.Is(err, store.ErrBudgetExhausted):
		writeAPIError(w, http.StatusPaymentRequired, "budget_exhausted", policy.Truncate(err.Error(), 500), false)
	case errors.Is(err, modelgateway.ErrModelUnavailable):
		writeAPIError(w, http.StatusServiceUnavailable, "model_unavailable", policy.Truncate(err.Error(), 500), true)
	case errors.As(err, &provErr):
		if provErr.Retryable {
			writeAPIError(w, http.StatusTooManyRequests, "rate_limited", policy.Truncate(provErr.Message, 500), true)
		} else {
			// Provider rejected the request (bad key, invalid model, policy
			// refusal): retrying identical input will not help.
			writeAPIError(w, http.StatusServiceUnavailable, "model_unavailable", policy.Truncate(provErr.Message, 500), false)
		}
	case errors.Is(err, context.DeadlineExceeded):
		writeAPIError(w, http.StatusGatewayTimeout, "model_unavailable", "model call timed out", true)
	default:
		writeAPIError(w, http.StatusInternalServerError, "internal", "model gateway failure", true)
	}
}

type toolExecuteBody struct {
	Role      string          `json:"role"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

// handleToolExecute is the only path from an agent to the sandbox/filesystem.
func (s *Server) handleToolExecute(w http.ResponseWriter, r *http.Request) {
	claims, run, _, ok := s.authCapability(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "failed to read body", false)
		return
	}
	var body toolExecuteBody
	if err := json.Unmarshal(raw, &body); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body", false)
		return
	}
	if body.Role != claims.Role {
		writeAPIError(w, http.StatusForbidden, "capability_invalid", "capability token is bound to a different role", false)
		return
	}
	if run.Status != store.RunRunning || run.SandboxID == nil || *run.SandboxID == "" {
		writeJSON(w, http.StatusServiceUnavailable, tools.Result{OK: false, Error: &tools.ToolError{
			Code: tools.CodeSandboxUnavailable, Message: "no running sandbox for this run", Retryable: true,
		}})
		return
	}
	manifest, err := manifestFromJSON(run.Manifest)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, tools.Result{OK: false, Error: &tools.ToolError{
			Code: tools.CodeInternal, Message: "run manifest unavailable", Retryable: true,
		}})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Minute)
	defer cancel()
	res := s.broker.Execute(ctx, tools.Call{
		RunID: run.ID, SandboxID: *run.SandboxID, Role: claims.Role, Manifest: manifest,
		Tool: body.Tool, Arguments: body.Arguments,
	})
	if !res.OK && res.Error != nil && res.Error.Retryable {
		writeJSON(w, http.StatusServiceUnavailable, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func manifestFromJSON(raw []byte) (policy.Manifest, error) {
	if len(raw) == 0 {
		return policy.DefaultManifest(), nil
	}
	var m policy.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return policy.Manifest{}, err
	}
	if m.Version == 0 {
		return policy.DefaultManifest(), nil
	}
	return m.Normalize(), nil
}
