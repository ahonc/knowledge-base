package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/db"
	"github.com/bobikx/kb-mcp-go/internal/config"
	"github.com/bobikx/kb-mcp-go/internal/kb"
	"github.com/bobikx/kb-mcp-go/internal/mcpserver"
	"github.com/bobikx/kb-mcp-go/internal/migrate"
)

func usage() {
	fmt.Fprintf(os.Stderr, `kb-mcp — PostgreSQL knowledge base MCP server

Usage:
  kb-mcp                  stdio transport (default)
  kb-mcp --stdio          stdio transport
  kb-mcp --http [PORT]    streamable HTTP on /mcp (default port 2137)
  kb-mcp migrate          apply pending schema migrations
  kb-mcp migrate-status   show migration state
  kb-mcp export [DIR]     export markdown files (default KB_PATH)
  kb-mcp --version        print version

Environment:
  DATABASE_URL  Postgres connection URL
  KB_PATH       markdown export root
  KB_MCP_CONFIG explicit YAML config path
  KB_PERSONAL_EXTENSIONS=false  hide handbook/CV/timelog/changelog extension tools
`)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, _ := config.Load()
	configureLogging(cfg)
	mode := cfg.EffectiveTransport()
	httpPort := cfg.EffectiveHTTPPort()
	command := ""
	exportDir := ""

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--stdio":
			mode = "stdio"
		case "--http":
			mode = "http"
			if i+1 < len(args) {
				if port, err := strconv.Atoi(args[i+1]); err == nil {
					httpPort = port
					i++
				}
			}
		case "migrate", "migrate-status":
			command = args[i]
		case "export":
			command = "export"
			if i+1 < len(args) {
				exportDir = args[i+1]
				i++
			}
		case "--version", "-v":
			fmt.Println(mcpserver.Version)
			return nil
		case "--help", "-h":
			usage()
			return nil
		default:
			return fmt.Errorf("unknown option %q; use --help", args[i])
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch command {
	case "migrate", "migrate-status":
		return runMigrationCommand(ctx, command, cfg.EffectiveDatabaseURL())
	case "export":
		return runExport(ctx, cfg.EffectiveDatabaseURL(), cfg.EffectiveKBRoot(), exportDir)
	}

	repo, err := kb.Open(ctx, cfg.EffectiveDatabaseURL())
	if err != nil {
		return err
	}
	defer repo.Close()
	if err := repo.Ready(ctx); err != nil {
		return err
	}

	service := kb.NewService(repo)
	server := mcpserver.New(repo, service, cfg.EffectiveKBRoot(), cfg.EffectivePersonalExtensions())

	if mode == "http" {
		startExportSweeper(ctx, repo, cfg.EffectiveKBRoot())
		return serveHTTP(ctx, server, repo, httpPort)
	}
	if mode != "stdio" {
		return fmt.Errorf("unknown transport %q", mode)
	}
	return server.Run(ctx, &mcp.StdioTransport{})
}

func configureLogging(cfg *config.Config) {
	level := slog.LevelInfo
	switch cfg.EffectiveLogLevel() {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	options := &slog.HandlerOptions{Level: level}
	var handler slog.Handler
	if cfg.EffectiveLogFormat() == "json" {
		handler = slog.NewJSONHandler(os.Stderr, options)
	} else {
		handler = slog.NewTextHandler(os.Stderr, options)
	}
	slog.SetDefault(slog.New(handler))
}

func runMigrationCommand(ctx context.Context, command, databaseURL string) error {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()

	if command == "migrate-status" {
		rows, err := migrate.Status(ctx, pool, db.Migrations)
		if err != nil {
			return err
		}
		for _, row := range rows {
			state := "pending"
			if row.Applied {
				state = "applied " + row.AppliedAt.Format("2006-01-02 15:04:05")
			}
			fmt.Printf("%d %-40s %s\n", row.Migration.Version, row.Migration.Name, state)
		}
		return nil
	}

	applied, err := migrate.Apply(ctx, pool, db.Migrations)
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		fmt.Println("Schema is up to date.")
		return nil
	}
	for _, migration := range applied {
		fmt.Printf("applied %s\n", migration.Name)
	}
	return nil
}

func runExport(ctx context.Context, databaseURL, kbRoot, exportDir string) error {
	if exportDir == "" {
		exportDir = kbRoot
	}
	repo, err := kb.Open(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer repo.Close()
	count, err := repo.Export(ctx, exportDir, false)
	if err != nil {
		return err
	}
	fmt.Printf("Exported %d file(s) to %s\n", count, exportDir)
	return nil
}

// startExportSweeper mirrors the Crystal server's incremental markdown mirror:
// writes mark documents dirty in Postgres, and HTTP mode re-renders exactly
// those documents in the background. stdio mode deliberately stays ephemeral,
// just as in the Crystal implementation. Backup rotation is a separate
// operational surface and is not part of this MCP rewrite.
func startExportSweeper(ctx context.Context, repo *kb.Repo, kbRoot string) {
	intervalSeconds := 120 // Crystal default; override with KB_SWEEP_INTERVAL_SECONDS.
	if raw := os.Getenv("KB_SWEEP_INTERVAL_SECONDS"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			intervalSeconds = parsed
		}
	}
	go func() {
		ticker := time.NewTicker(time.Duration(intervalSeconds) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				count, err := repo.Export(ctx, kbRoot, true)
				if err != nil {
					slog.Error("sweeper export failed", "error", err)
				} else if count > 0 {
					slog.Info("sweeper exported dirty documents", "count", count)
				}
			}
		}
	}()
}

func serveHTTP(ctx context.Context, server *mcp.Server, repo *kb.Repo, port int) error {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		// Crystal kb-mcp expired idle sessions after 30 minutes; keep that
		// contract so long-running dashboards do not accumulate forever.
		SessionTimeout: 30 * time.Minute,
	})

	mux := http.NewServeMux()
	mux.Handle("/mcp", mcpHandler)
	mux.HandleFunc("/health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		if err := repo.Ready(r.Context()); err != nil {
			http.Error(w, "not ready: "+err.Error()+"\n", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})

	httpServer := &http.Server{
		Addr:              net.JoinHostPort(os.Getenv("KB_HTTP_HOST"), strconv.Itoa(port)),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("kb-mcp HTTP listening", "addr", httpServer.Addr)
		errCh <- httpServer.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
