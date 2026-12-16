package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaults(t *testing.T) {
	for _, key := range []string{"DATABASE_URL", "KB_PATH", "PGUSER"} {
		t.Setenv(key, "")
	}
	cfg := &Config{}
	if got := cfg.EffectiveHTTPPort(); got != 2137 {
		t.Errorf("http port = %d, want 2137", got)
	}
	if got := cfg.EffectiveTransport(); got != "stdio" {
		t.Errorf("transport = %q, want stdio", got)
	}
	if got := cfg.EffectiveLogLevel(); got != "info" {
		t.Errorf("log level = %q, want info", got)
	}
	if got := cfg.EffectiveLogFormat(); got != "short" {
		t.Errorf("log format = %q, want short", got)
	}
	wantRoot := filepath.Join(homeDir(), "projects", "claude")
	if got := cfg.EffectiveKBRoot(); got != wantRoot {
		t.Errorf("kb root = %q, want %q", got, wantRoot)
	}
	url := cfg.EffectiveDatabaseURL()
	if !strings.HasPrefix(url, "postgres://") || !strings.HasSuffix(url, "@localhost:5432/kb_mcp") {
		t.Errorf("database url = %q, want postgres://<user>@localhost:5432/kb_mcp", url)
	}
}

func TestPersonalExtensionsConfig(t *testing.T) {
	t.Setenv("KB_PERSONAL_EXTENSIONS", "")
	if got := (&Config{}).EffectivePersonalExtensions(); !got {
		t.Error("personal extensions must default on for Crystal compatibility")
	}

	disabled := false
	if got := (&Config{PersonalExtensions: &disabled}).EffectivePersonalExtensions(); got {
		t.Error("explicit YAML false must disable personal extensions")
	}

	t.Setenv("KB_PERSONAL_EXTENSIONS", "true")
	if got := (&Config{PersonalExtensions: &disabled}).EffectivePersonalExtensions(); !got {
		t.Error("environment must override YAML false")
	}
	t.Setenv("KB_PERSONAL_EXTENSIONS", "off")
	if got := (&Config{}).EffectivePersonalExtensions(); got {
		t.Error("environment off must disable personal extensions")
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://envhost/db")
	t.Setenv("KB_PATH", "/env/kb")
	cfg := &Config{DatabaseURL: "postgres://filehost/db", KBRoot: "/file/kb"}
	if got := cfg.EffectiveDatabaseURL(); got != "postgres://envhost/db" {
		t.Errorf("database url = %q, env must win over file", got)
	}
	if got := cfg.EffectiveKBRoot(); got != "/env/kb" {
		t.Errorf("kb root = %q, env must win over file", got)
	}
}

func TestConfigFileValues(t *testing.T) {
	for _, key := range []string{"DATABASE_URL", "KB_PATH"} {
		t.Setenv(key, "")
	}
	cfg := &Config{
		DatabaseURL: "postgres://filehost/db",
		KBRoot:      "/file/kb",
		HTTPPort:    3000,
		Transport:   "http",
		LogLevel:    "DEBUG",
	}
	if got := cfg.EffectiveDatabaseURL(); got != "postgres://filehost/db" {
		t.Errorf("database url = %q", got)
	}
	if got := cfg.EffectiveKBRoot(); got != "/file/kb" {
		t.Errorf("kb root = %q", got)
	}
	if got := cfg.EffectiveHTTPPort(); got != 3000 {
		t.Errorf("http port = %d", got)
	}
	if got := cfg.EffectiveTransport(); got != "http" {
		t.Errorf("transport = %q", got)
	}
	if got := cfg.EffectiveLogLevel(); got != "debug" {
		t.Errorf("log level = %q, want lowercase debug", got)
	}
}

func TestLoadLookupOrder(t *testing.T) {
	kbDir := t.TempDir()
	xdgDir := t.TempDir()
	explicit := filepath.Join(t.TempDir(), "explicit.yaml")

	os.WriteFile(filepath.Join(kbDir, ".kb-mcp.yaml"), []byte("http_port: 1111\n"), 0o644)
	os.MkdirAll(filepath.Join(xdgDir, "kb-mcp"), 0o755)
	os.WriteFile(filepath.Join(xdgDir, "kb-mcp", "config.yaml"), []byte("http_port: 2222\n"), 0o644)

	t.Setenv("KB_PATH", kbDir)
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	// Without KB_MCP_CONFIG the kb-local file wins. Empty string is
	// treated as unset everywhere, so no real unsetting is needed.
	t.Setenv("KB_MCP_CONFIG", "")
	cfg, source := Load()
	if cfg.HTTPPort != 1111 || source != filepath.Join(kbDir, ".kb-mcp.yaml") {
		t.Errorf("kb-local: port=%d source=%q", cfg.HTTPPort, source)
	}

	// Explicit path comes first even when it does not exist yet — fallthrough
	// to kb-local — then wins once written.
	t.Setenv("KB_MCP_CONFIG", explicit)
	cfg, _ = Load()
	if cfg.HTTPPort != 1111 {
		t.Errorf("missing explicit should fall through to kb-local: port=%d", cfg.HTTPPort)
	}
	os.WriteFile(explicit, []byte("http_port: 3333\n"), 0o644)
	cfg, source = Load()
	if cfg.HTTPPort != 3333 || source != explicit {
		t.Errorf("explicit: port=%d source=%q", cfg.HTTPPort, source)
	}
}

func TestLoadSkipsUnparseable(t *testing.T) {
	kbDir := t.TempDir()
	os.WriteFile(filepath.Join(kbDir, ".kb-mcp.yaml"), []byte("\tbad: [yaml"), 0o644)
	xdgDir := t.TempDir()
	os.MkdirAll(filepath.Join(xdgDir, "kb-mcp"), 0o755)
	os.WriteFile(filepath.Join(xdgDir, "kb-mcp", "config.yaml"), []byte("http_port: 2222\n"), 0o644)

	t.Setenv("KB_PATH", kbDir)
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("KB_MCP_CONFIG", "")

	cfg, _ := Load()
	if cfg.HTTPPort != 2222 {
		t.Errorf("port = %d, want fallthrough to xdg config after bad yaml", cfg.HTTPPort)
	}
}

func TestLoadDefaultsWhenNothingExists(t *testing.T) {
	t.Setenv("KB_PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KB_MCP_CONFIG", "")
	// HOME still has whatever the user has; only assert no crash and a config.
	cfg, _ := Load()
	if cfg == nil {
		t.Fatal("nil config")
	}
}

func TestMCPTokenConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	t.Setenv("KB_MCP_CONFIG", path)
	t.Setenv("KB_MCP_TOKEN", "")
	t.Setenv("KB_PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if _, _, err := LoadChecked(); err == nil {
		t.Fatal("missing explicit config not reported")
	}
	for _, body := range []string{"mcp_token: [", "mcp_token: \"\"", "mcp_token: yaml-token"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := LoadChecked()
		switch body {
		case "mcp_token: [":
			if err == nil {
				t.Error("malformed file not reported")
			}
		case "mcp_token: \"\"":
			if err != nil || cfg.EffectiveMCPToken() != "" {
				t.Error("expected open access")
			}
		default:
			if err != nil || cfg.EffectiveMCPToken() != "yaml-token" {
				t.Error("expected YAML token")
			}
			t.Setenv("KB_MCP_TOKEN", "env-token")
			if cfg.EffectiveMCPToken() != "env-token" {
				t.Error("environment should override YAML")
			}
		}
	}
}
