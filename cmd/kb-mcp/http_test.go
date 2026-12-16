package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bobikx/kb-mcp-go/internal/config"
)

func TestHTTPBearer(t *testing.T) {
	t.Setenv("KB_MCP_TOKEN", "")
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("KB_MCP_CONFIG", path)
	if err := os.WriteFile(path, []byte("mcp_token: test-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.LoadChecked()
	if err != nil {
		t.Fatal(err)
	}
	backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	handler, err := httpRoutes(backend, func(context.Context) error { return nil }, cfg.EffectiveMCPToken())
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST", "DELETE"} {
		for _, tc := range []struct {
			auth []string
			want int
		}{
			{nil, http.StatusUnauthorized},
			{[]string{"Bearer wrong"}, http.StatusUnauthorized},
			{[]string{"Basic test-token"}, http.StatusUnauthorized},
			{[]string{"Bearer test-token", "Bearer wrong"}, http.StatusUnauthorized},
			{[]string{"Bearer test-token"}, http.StatusNoContent},
			{[]string{"bearer test-token"}, http.StatusNoContent},
		} {
			r := httptest.NewRequest(method, "/mcp", nil)
			for _, auth := range tc.auth {
				r.Header.Add("Authorization", auth)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("%s %v: got %d, want %d", method, tc.auth, w.Code, tc.want)
			}
			if tc.want == http.StatusUnauthorized && !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Bearer") {
				t.Error("missing Bearer challenge")
			}
		}
	}
	for _, path := range []string{"/health/live", "/health/ready"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestHTTPBearerConfig(t *testing.T) {
	backend := http.NotFoundHandler()
	t.Setenv("KB_MCP_TOKEN", "two words")
	if _, err := httpRoutes(backend, nil, (&config.Config{}).EffectiveMCPToken()); err == nil {
		t.Error("malformed token accepted")
	}
	var logs strings.Builder
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	for _, mode := range []string{"empty", "unset"} {
		logs.Reset()
		if mode == "empty" {
			t.Setenv("KB_MCP_TOKEN", "")
		} else if err := os.Unsetenv("KB_MCP_TOKEN"); err != nil {
			t.Fatal(err)
		}
		handler, err := httpRoutes(backend, nil, (&config.Config{}).EffectiveMCPToken())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/mcp", nil))
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: request did not reach backend: %d", mode, w.Code)
		}
		if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "/mcp is open") {
			t.Errorf("%s: missing warning", mode)
		}
	}
}
