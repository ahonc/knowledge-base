// Package config loads kb-mcp configuration exactly like the Crystal
// implementation: YAML file from the first existing lookup location, with
// individual values overridable by environment variables.
//
// Precedence for individual values:
//
//	CLI args > env vars > config file > defaults
//
// CLI overrides are applied by the caller, not here.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config holds the YAML keys this server actually uses. Legacy first-attempt
// importer/index keys are deliberately not carried as dead configuration; YAML
// parsing simply ignores them. Every field is optional, and the Effective*
// methods supply env overrides and defaults.
type Config struct {
	// Knowledge base root directory. Env override: KB_PATH.
	// Default: ~/projects/claude.
	KBRoot string `yaml:"kb_root"`

	// Log level: debug, info, warn, error. Default: info.
	LogLevel string `yaml:"log_level"`

	// Log format: short (human) or json (structured). Default: short.
	LogFormat string `yaml:"log_format"`

	// Default transport: stdio or http. Default: stdio.
	Transport string `yaml:"transport"`

	// HTTP port when transport is http. Default: 2137.
	HTTPPort int `yaml:"http_port"`

	// Shared Bearer credential for HTTP /mcp only.
	MCPToken string `yaml:"mcp_token"`

	// Postgres connection URL. Env override: DATABASE_URL.
	// Default: postgres://<user>@localhost:5432/kb_mcp.
	DatabaseURL string `yaml:"database_url"`

	// Personal extension tools (handbook/assets, CV, timelog, usage,
	// changelog, project merge). Env override: KB_PERSONAL_EXTENSIONS.
	// Pointer because false is a meaningful explicit choice; nil means the
	// compatibility default.
	PersonalExtensions *bool `yaml:"personal_extensions"`
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func defaultKBRoot() string {
	return filepath.Join(homeDir(), "projects", "claude")
}

// LookupPaths returns the config file search order:
//  1. $KB_MCP_CONFIG (explicit path)
//  2. $KB_PATH/.kb-mcp.yaml (or the default kb root when KB_PATH is unset)
//  3. $XDG_CONFIG_HOME/kb-mcp/config.yaml
//  4. ~/.config/kb-mcp/config.yaml
func LookupPaths() []string {
	var paths []string
	if envPath := os.Getenv("KB_MCP_CONFIG"); envPath != "" {
		paths = append(paths, envPath)
	}
	kbPath := os.Getenv("KB_PATH")
	if kbPath == "" {
		kbPath = defaultKBRoot()
	}
	paths = append(paths, filepath.Join(kbPath, ".kb-mcp.yaml"))
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		paths = append(paths, filepath.Join(xdg, "kb-mcp", "config.yaml"))
	}
	paths = append(paths, filepath.Join(homeDir(), ".config", "kb-mcp", "config.yaml"))
	return paths
}

// Load reads the first existing config file in the lookup order. Like the
// Crystal version it never fails hard: an unreadable or unparseable file
// warns on stderr and the search continues. The returned string is the file
// the config came from, empty when defaults are in use.
func Load() (*Config, string) {
	cfg, path, _ := LoadChecked()
	return cfg, path
}

// LoadChecked preserves fallback for CLI commands but reports skipped files
// so HTTP cannot accidentally start without authentication after a config error.
func LoadChecked() (*Config, string, error) {
	var skipped error
	for _, path := range LookupPaths() {
		content, err := os.ReadFile(path)
		if err != nil {
			if skipped == nil && (!os.IsNotExist(err) || path == os.Getenv("KB_MCP_CONFIG")) {
				skipped = fmt.Errorf("cannot read config: %w", err)
			}
			continue
		}
		cfg := &Config{}
		if err := yaml.Unmarshal(content, cfg); err != nil {
			// YAML errors may quote a secret from the input.
			if skipped == nil {
				skipped = fmt.Errorf("invalid YAML configuration at %s", path)
			}
			fmt.Fprintf(os.Stderr, "[kb-mcp] Warning: failed to parse config at %s\n", path)
			continue
		}
		fmt.Fprintf(os.Stderr, "[kb-mcp] Loaded config from %s\n", path)
		return cfg, path, skipped
	}
	return &Config{}, "", skipped
}

func (c *Config) EffectiveMCPToken() string {
	if token := os.Getenv("KB_MCP_TOKEN"); token != "" {
		return token
	}
	return c.MCPToken
}

// EffectiveDatabaseURL resolves DATABASE_URL env > config > default. The
// default targets a dedicated kb_mcp database on local Postgres using the OS
// user, matching Postgres.app's peer-style default.
func (c *Config) EffectiveDatabaseURL() string {
	if env := os.Getenv("DATABASE_URL"); env != "" {
		return env
	}
	if c.DatabaseURL != "" {
		return c.DatabaseURL
	}
	user := os.Getenv("PGUSER")
	if user == "" {
		user = os.Getenv("USER")
	}
	if user == "" {
		user = os.Getenv("LOGNAME")
	}
	if user == "" {
		user = "postgres"
	}
	return "postgres://" + user + "@localhost:5432/kb_mcp"
}

// EffectiveKBRoot resolves KB_PATH env > config > ~/projects/claude.
func (c *Config) EffectiveKBRoot() string {
	if env := os.Getenv("KB_PATH"); env != "" {
		return env
	}
	if c.KBRoot != "" {
		return c.KBRoot
	}
	return defaultKBRoot()
}

// EffectiveLogLevel returns the configured level lowercased if it is one of
// debug/info/warn/error, else the default info.
func (c *Config) EffectiveLogLevel() string {
	return severityOr(c.LogLevel, "info")
}

func severityOr(value, fallback string) string {
	switch strings.ToLower(value) {
	case "debug", "info", "warn", "error":
		return strings.ToLower(value)
	}
	return fallback
}

// EffectiveLogFormat is "json" for structured output, anything else means
// the human short format.
func (c *Config) EffectiveLogFormat() string {
	if strings.ToLower(c.LogFormat) == "json" {
		return "json"
	}
	return "short"
}

// EffectiveTransport is "http" or the default "stdio".
func (c *Config) EffectiveTransport() string {
	if strings.ToLower(c.Transport) == "http" {
		return "http"
	}
	return "stdio"
}

func (c *Config) EffectiveHTTPPort() int {
	if c.HTTPPort != 0 {
		return c.HTTPPort
	}
	return 2137
}

// EffectivePersonalExtensions resolves the optional personal-tool surface.
// The default is true because exact Crystal compatibility includes those
// tools; a generic knowledge-base deployment can set it false and keep only
// the core chunk/project/task/write/read tools.
func (c *Config) EffectivePersonalExtensions() bool {
	if env := strings.ToLower(strings.TrimSpace(os.Getenv("KB_PERSONAL_EXTENSIONS"))); env != "" {
		switch env {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	if c.PersonalExtensions != nil {
		return *c.PersonalExtensions
	}
	return true
}
