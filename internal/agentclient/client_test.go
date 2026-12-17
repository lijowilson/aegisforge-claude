package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInvokeSuccess(t *testing.T) {
	var gotSecret, gotPath string
	var gotBody InvokeRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSecret = r.Header.Get("X-Aegis-Invoke-Secret")
		gotPath = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, `{"artifact":{"summary":"ok"},"usage":{"turns":3,"tool_calls":4}}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "shared-secret")
	resp, err := c.Invoke(context.Background(), InvokeRequest{
		InvocationID: "inv-1", RunID: "run-1", TaskID: "task-1", Role: "architect",
		CapabilityToken: "afc1.abc.def", Goal: map[string]any{"issue": map[string]any{"number": 1}},
		Limits: Limits{MaxTurns: 10, MaxToolCalls: 20, TimeoutSeconds: 60},
	})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if gotSecret != "shared-secret" || gotPath != "/v1/invoke" {
		t.Errorf("request headers/path wrong: %q %q", gotSecret, gotPath)
	}
	if gotBody.Role != "architect" || gotBody.CapabilityToken != "afc1.abc.def" || gotBody.Limits.MaxTurns != 10 {
		t.Errorf("body wrong: %+v", gotBody)
	}
	if string(resp.Artifact) != `{"summary":"ok"}` || resp.Usage.Turns != 3 || resp.Usage.ToolCalls != 4 {
		t.Errorf("response wrong: %+v", resp)
	}
}

func TestInvokeErrorMapping(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		{402, `{"error":{"code":"budget_exhausted","message":"no money","retryable":false}}`, "budget_exhausted", false},
		{422, `{"error":{"code":"invalid_output","message":"bad","retryable":false}}`, "invalid_output", false},
		{503, `{"error":{"code":"model_unavailable","message":"down","retryable":true}}`, "model_unavailable", true},
		{500, `oops plain text`, "internal", true},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		c := New(srv.URL, "s")
		_, err := c.Invoke(context.Background(), InvokeRequest{Role: "qa"})
		srv.Close()
		var re *RemoteError
		if !errors.As(err, &re) {
			t.Fatalf("status %d: expected RemoteError, got %v", tc.status, err)
		}
		if re.Code != tc.code || re.Retryable != tc.retryable || re.StatusCode != tc.status {
			t.Errorf("status %d: got %+v", tc.status, re)
		}
	}
}

func TestInvokeEmptyOrMalformedSuccessIsRetryable(t *testing.T) {
	for _, body := range []string{`{}`, `{"artifact":null}`, `not json`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
		c := New(srv.URL, "s")
		_, err := c.Invoke(context.Background(), InvokeRequest{Role: "qa"})
		srv.Close()
		var re *RemoteError
		if !errors.As(err, &re) || re.Code != "invalid_output" || !re.Retryable {
			t.Errorf("body %q: expected retryable invalid_output, got %v", body, err)
		}
	}
}
