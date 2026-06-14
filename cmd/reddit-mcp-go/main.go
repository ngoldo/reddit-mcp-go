// Command reddit-mcp-go is a Reddit MCP server built on
// github.com/modelcontextprotocol/go-sdk.
//
// This entry point is COMPLETE wiring (not a stub): .env loading, flag
// handling, config parsing, startup logging, transport selection, the
// optional bearer gate, and graceful shutdown. The business logic it calls
// (config.Load, the reddit client, tool handlers, formatters) is stubbed for
// parallel implementation — see the .spec/ directory for the contracts.
//
// Logging decision: general diagnostics go through slog (stderr). The
// verbatim "[Setup] …" / "[Error] …" / "[Auth] …" / "[Shutdown] …" lines
// from .spec/client.md §2 bypass slog and are printed raw to stderr,
// byte-for-byte. stdout is reserved exclusively for the stdio MCP
// transport.
//
// Transport decision (.spec/client.md §1, §8b): TRANSPORT_TYPE of exactly
// "httpStream" or "http" selects Streamable HTTP on HOST:PORT with the MCP
// endpoint at /mcp and a legacy SSE endpoint at /sse (NewSSEHandler, for
// pre-2025-03-26 clients). Everything else, including unset, is
// stdio. The /mcp endpoint is additionally wrapped in the stdlib
// CrossOriginProtection (the SDK disabled origin checks by default in
// v1.6.x; .spec/gosdk.md §8). When OAUTH_ENABLED=true the bearer gate wraps
// BOTH /mcp and /sse.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ngoldo/reddit-mcp-go/internal/config"
	"github.com/ngoldo/reddit-mcp-go/internal/reddit"
	"github.com/ngoldo/reddit-mcp-go/internal/server"
)

// Version is injected at build time:
//
//	go build -ldflags "-X main.Version=x.y.z" ./cmd/reddit-mcp-go
//
// (see the Makefile). The "dev" fallback marks non-release builds.
var Version = "dev"

const shutdownMessage = "[Shutdown] Shutting down Reddit MCP Server..."

const helpText = `reddit-mcp-go — Reddit MCP server in Go, built on github.com/modelcontextprotocol/go-sdk

Usage:
  reddit-mcp-go [--version|-v] [--help|-h]

Runs an MCP server exposing Reddit tools over stdio (default) or
Streamable HTTP (TRANSPORT_TYPE=httpStream|http).

Environment variables:
  REDDIT_CLIENT_ID        Reddit OAuth app client id (required for authenticated mode)
  REDDIT_CLIENT_SECRET    Reddit OAuth app client secret
  REDDIT_USER_AGENT       Custom User-Agent (default: auto-generated)
  REDDIT_USERNAME         Reddit username (enables write operations)
  REDDIT_PASSWORD         Reddit password (enables write operations)
  REDDIT_AUTH_MODE        auto | authenticated | anonymous (default: auto)
  REDDIT_SAFE_MODE        off | standard | strict (default: standard)
  REDDIT_BOT_DISCLOSURE   auto | off (default: off)
  REDDIT_BOT_FOOTER       Custom bot-disclosure footer (used when disclosure is auto)
  REDDIT_CACHE            on | off (default: on)
  REDDIT_CACHE_MAX_MB     Response-cache byte budget in MB (default: 50)
  TRANSPORT_TYPE          stdio (default) | httpStream | http
  PORT                    HTTP listen port (default: 3000)
  HOST                    HTTP listen host (default: 127.0.0.1)
  OAUTH_ENABLED           "true" enables bearer-token protection on /mcp and /sse
  OAUTH_TOKEN             Bearer token (default: auto-generated, 64 hex chars)
`

func main() {
	for _, arg := range os.Args[1:] {
		switch arg {
		case "--version", "-v":
			fmt.Println(Version)
			return
		case "--help", "-h":
			fmt.Print(helpText)
			return
		}
	}

	// Mirrors dotenv.config({ quiet: true }): a missing .env is not an
	// error, and godotenv.Load never overrides already-set variables.
	_ = godotenv.Load()

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cfg, err := config.Load(Version)
	if err != nil {
		// Load errors carry the verbatim "[Error] …" lines, newline-separated.
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}

	if cfg.OAuthEnabled && cfg.OAuthTokenGenerated {
		fmt.Fprintf(os.Stderr, "[Auth] Generated OAuth token: %s\n", cfg.OAuthToken)
	}

	client := reddit.New(cfg)
	fmt.Fprintln(os.Stderr, "[Setup] Reddit client initialized")
	fmt.Fprintf(os.Stderr, "[Setup] Authentication mode: %s\n", cfg.AuthMode)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Startup connectivity check (.spec/client.md §2 steps 5-6): anonymous
	// and credential-less auto degrade gracefully; credentialed modes
	// fail fast on bad app credentials.
	if cfg.AuthMode == config.AuthModeAnonymous || !cfg.HasCredentials {
		fmt.Fprintln(os.Stderr, "[Setup] Using anonymous Reddit API (~10 req/min)")
		fmt.Fprintln(os.Stderr, "[Setup] No authentication required - ready to use!")
	} else {
		fmt.Fprintln(os.Stderr, "[Setup] Testing Reddit API connection...")
		if err := client.CheckAuthentication(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "[Error] ✗ Failed to connect to Reddit API")
			fmt.Fprintln(os.Stderr, "[Error] Please check your REDDIT_CLIENT_ID and REDDIT_CLIENT_SECRET")
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "[Setup] ✓ Reddit API connection successful")
		fmt.Fprintln(os.Stderr, "[Setup] Using OAuth Reddit API (60-100 req/min)")
	}

	// Write-credential status (step 7): both fields must be non-empty.
	if cfg.Username != "" && cfg.Password != "" {
		fmt.Fprintf(os.Stderr, "[Setup] ✓ User authenticated as: %s\n", cfg.Username)
		fmt.Fprintln(os.Stderr, "[Setup] Write operations enabled (posting, replying, editing, deleting)")
	} else {
		fmt.Fprintln(os.Stderr, "[Setup] Read-only mode (no user credentials)")
		fmt.Fprintln(os.Stderr, "[Setup] For write operations, set REDDIT_USERNAME and REDDIT_PASSWORD")
	}

	// Safe-mode status (step 8).
	if cfg.SafeMode.Enabled {
		fmt.Fprintf(os.Stderr, "[Setup] ✓ Safe mode enabled: %s\n", cfg.SafeMode.Mode)
		fmt.Fprintf(os.Stderr, "[Setup]   - Write delay: %dms between operations\n", cfg.SafeMode.WriteDelay.Milliseconds())
		fmt.Fprintf(os.Stderr, "[Setup]   - Duplicate detection: enabled (tracking last %d items)\n", cfg.SafeMode.MaxRecentHashes)
	} else {
		fmt.Fprintln(os.Stderr, "[Setup] Safe mode: off (explicitly disabled — ensure compliance with Reddit's Responsible Builder Policy)")
	}

	// Bot-disclosure status (step 9).
	if cfg.BotDisclosure.Enabled {
		fmt.Fprintln(os.Stderr, "[Setup] ✓ Bot disclosure: enabled (automated content will include bot footer)")
	} else {
		fmt.Fprintln(os.Stderr, "[Setup] Bot disclosure: off")
		fmt.Fprintln(os.Stderr, "[Setup] For Reddit policy compliance, consider REDDIT_BOT_DISCLOSURE=auto")
	}

	srv := server.NewServer(cfg, client)

	if cfg.HTTPMode {
		runHTTP(ctx, cfg, srv)
		return
	}
	fmt.Fprintln(os.Stderr, "[Setup] Starting in stdio mode")
	runStdio(ctx, srv)
}

// runStdio serves a single MCP session over stdin/stdout. Run blocks until
// the client disconnects or ctx is cancelled (SIGINT/SIGTERM).
func runStdio(ctx context.Context, srv *mcp.Server) {
	err := srv.Run(ctx, &mcp.StdioTransport{})
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, shutdownMessage)
		return
	}
	if err != nil {
		slog.Error("stdio transport terminated", "error", err)
		os.Exit(1)
	}
}

// runHTTP serves Streamable HTTP at /mcp (plus legacy SSE at /sse) and shuts
// down gracefully on ctx cancellation: HTTP listener drain first, then any
// still-open MCP sessions (the SDK has no handler-level Close —
// .spec/gosdk.md §7).
func runHTTP(ctx context.Context, cfg *config.Config, srv *mcp.Server) {
	streamable := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{},
	)
	sse := mcp.NewSSEHandler(
		func(*http.Request) *mcp.Server { return srv },
		&mcp.SSEOptions{},
	)

	var mcpHandler http.Handler = streamable
	var sseHandler http.Handler = sse
	if cfg.OAuthEnabled {
		gate := server.BearerTokenMiddleware(cfg.OAuthToken)
		mcpHandler = gate(mcpHandler)
		sseHandler = gate(sseHandler)
	}

	// SDK v1.6.x ships with cross-origin protection OFF by default; wrap the
	// modern endpoint with the stdlib protection per .spec/gosdk.md §8.
	protection := http.NewCrossOriginProtection()

	mux := http.NewServeMux()
	mux.Handle("/mcp", protection.Handler(mcpHandler))
	mux.Handle("/sse", sseHandler)

	httpServer := &http.Server{
		Addr:    net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)),
		Handler: mux,
	}

	fmt.Fprintf(os.Stderr, "[Setup] Starting HTTP server on %s:%d\n", cfg.Host, cfg.Port)
	errCh := make(chan error, 1)
	go func() { errCh <- httpServer.ListenAndServe() }()
	fmt.Fprintf(os.Stderr, "[Setup] HTTP server ready at http://%s:%d/mcp\n", cfg.Host, cfg.Port)
	fmt.Fprintf(os.Stderr, "[Setup] SSE endpoint available at http://%s:%d/sse\n", cfg.Host, cfg.Port)

	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			slog.Error("HTTP server failed", "error", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, shutdownMessage)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			slog.Error("HTTP shutdown error", "error", err)
		}
		for session := range srv.Sessions() {
			_ = session.Close()
		}
	}
}
