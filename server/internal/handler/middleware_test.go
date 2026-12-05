package handler

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecoverPanicMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	h := RecoverPanic(logger)(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("boom")
	}))

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/panic", nil))

	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "internal_error") {
		t.Fatalf("expected internal_error json body, got %s", rr.Body.String())
	}
	if !strings.Contains(logBuf.String(), "boom") {
		t.Fatalf("expected panic to be logged, got %s", logBuf.String())
	}
}

func TestAccessLogMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	h := AccessLog(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	req := httptest.NewRequest(http.MethodPost, "/api/v1/sync/cookies", nil)
	req.Header.Set("Authorization", "Bearer super_secret_token_should_never_be_logged")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)

	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rr.Code)
	}
	if rr.Header().Get("X-Request-Id") == "" {
		t.Fatal("expected X-Request-Id response header")
	}
	logged := logBuf.String()
	if strings.Contains(logged, "super_secret_token_should_never_be_logged") {
		t.Fatal("Authorization token leaked into access logs")
	}
	if !strings.Contains(logged, `"status":201`) {
		t.Fatalf("expected status 201 in access log, got %s", logged)
	}
}

func TestCORSMiddleware(t *testing.T) {
	t.Run("wildcard allows preflight", func(t *testing.T) {
		called := false
		h := CORS("*")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		}))

		req := httptest.NewRequest(http.MethodOptions, "/api/v1/sync/cookies", nil)
		req.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		if called {
			t.Fatal("OPTIONS preflight should short-circuit before next handler")
		}
		if rr.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rr.Code)
		}
		if rr.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("unexpected ACAO header: %q", rr.Header().Get("Access-Control-Allow-Origin"))
		}
	})

	t.Run("specific origin allowlist", func(t *testing.T) {
		h := CORS("chrome-extension://allowed-id, https://admin.local")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		// Matching origin
		reqOK := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		reqOK.Header.Set("Origin", "chrome-extension://allowed-id")
		rrOK := httptest.NewRecorder()
		h.ServeHTTP(rrOK, reqOK)
		if rrOK.Header().Get("Access-Control-Allow-Origin") != "chrome-extension://allowed-id" {
			t.Fatalf("expected matching origin header, got %q", rrOK.Header().Get("Access-Control-Allow-Origin"))
		}
		if rrOK.Header().Get("Vary") != "Origin" {
			t.Fatalf("expected Vary: Origin, got %q", rrOK.Header().Get("Vary"))
		}

		// Non-matching origin
		reqBlocked := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		reqBlocked.Header.Set("Origin", "https://evil.example.com")
		rrBlocked := httptest.NewRecorder()
		h.ServeHTTP(rrBlocked, reqBlocked)
		if rrBlocked.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected ACAO header for disallowed origin: %q", rrBlocked.Header().Get("Access-Control-Allow-Origin"))
		}
	})
}
