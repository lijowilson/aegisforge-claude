package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSPAHandler(t *testing.T) {
	h := Handler()

	get := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Root serves the embedded index.html.
	rec := get(http.MethodGet, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<div id="root"`) {
		t.Fatalf("GET / = %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("index content type = %q", ct)
	}

	// Client-side routes fall back to index.html.
	for _, route := range []string{"/runs/abc-123", "/settings", "/some/deep/link"} {
		rec = get(http.MethodGet, route)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<div id="root"`) {
			t.Errorf("SPA fallback for %s failed: %d", route, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("index cache control = %q", rec.Header().Get("Cache-Control"))
		}
	}

	// Unknown API paths must not return HTML.
	for _, route := range []string{"/api/v1/does-not-exist", "/api/nope", "/webhooks/other"} {
		rec = get(http.MethodGet, route)
		if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Errorf("unknown API path %s = %d %q", route, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	// Non-GET/HEAD methods are rejected.
	rec = get(http.MethodPost, "/")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d, want 405", rec.Code)
	}

	// HEAD returns headers without a body.
	rec = get(http.MethodHead, "/")
	if rec.Code != http.StatusOK {
		t.Errorf("HEAD / = %d", rec.Code)
	}
	if b, _ := io.ReadAll(rec.Body); len(b) != 0 {
		t.Errorf("HEAD / returned a body")
	}
}
