// Copyright 2026 eat-pray-ai & OpenWaygate
// SPDX-License-Identifier: Apache-2.0

// Package cobramcp bridges Cobra CLI applications and MCP servers.
package cobramcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/spf13/cobra"
)

const (
	mcpShort       = "Start MCP server"
	mcpLong        = "Start MCP server to handle requests from clients"
	modeUsage      = "stdio|http"
	hostUsage      = "Host to bind for HTTP mode"
	portUsage      = "Port to listen on for HTTP mode"
	baseURLUsage   = "Base URL for the MCP server (default http://<host>:<port>)"
	statelessUsage = "Enable stateless HTTP mode (required for MCP 2026-07-28 clients)"

	wellKnownOAuthPath = "/.well-known/oauth-protected-resource"

	defaultPageSize        = 100
	defaultReadHeaderTime  = 10 * time.Second
	defaultShutdownTimeout = 10 * time.Second
)

// Config configures the MCP server and cobra command.
type Config struct {
	Implementation *mcp.Implementation
	Auth           *AuthConfig
	// HTTPOptions configures streamable HTTP; --stateless overrides Stateless.
	HTTPOptions  *mcp.StreamableHTTPOptions
	StdioOptions *mcp.StdioTransport
	// ServerOptions defaults PageSize to 100 and Capabilities to &mcp.ServerCapabilities{}.
	ServerOptions *mcp.ServerOptions
	// StdioOnly hides HTTP flags and forces stdio mode.
	StdioOnly bool
}

// AuthConfig configures OAuth Bearer auth for HTTP mode.
type AuthConfig struct {
	// ResourceMetadata is served at /.well-known/oauth-protected-resource;
	// auto-derived from baseUrl, AuthorizationServers, and BearerOptions.Scopes when nil.
	ResourceMetadata     *oauthex.ProtectedResourceMetadata
	TokenVerifier        auth.TokenVerifier
	BearerOptions        *auth.RequireBearerTokenOptions
	AuthorizationServers []string
}

// ServerAndCommand creates an MCP server and its "mcp" cobra subcommand.
// It panics if cfg or cfg.Implementation is nil, or if cfg.Auth is non-nil
// with a nil TokenVerifier.
func ServerAndCommand(cfg *Config) (*mcp.Server, *cobra.Command) {
	if cfg == nil {
		panic("cobramcp: nil Config")
	}
	if cfg.Implementation == nil {
		panic("cobramcp: nil Config.Implementation")
	}
	if cfg.Auth != nil && cfg.Auth.TokenVerifier == nil {
		panic("cobramcp: nil AuthConfig.TokenVerifier")
	}
	server := newServer(cfg)
	cmd := newCommand(cfg, server)
	return server, cmd
}

func newServer(cfg *Config) *mcp.Server {
	var opts mcp.ServerOptions
	if cfg.ServerOptions != nil {
		opts = *cfg.ServerOptions
	}
	opts.PageSize = cmp.Or(opts.PageSize, defaultPageSize)
	if opts.Capabilities == nil {
		opts.Capabilities = &mcp.ServerCapabilities{}
	}

	return mcp.NewServer(cfg.Implementation, &opts)
}

// NewHTTPHandler creates an unauthenticated streamable-HTTP handler for server.
func NewHTTPHandler(server *mcp.Server, opts *mcp.StreamableHTTPOptions) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server }, opts,
	)
}

func buildHTTPHandler(cfg *Config, server *mcp.Server, authCfg *AuthConfig, stateless bool) http.Handler {
	var opts mcp.StreamableHTTPOptions
	if cfg.HTTPOptions != nil {
		opts = *cfg.HTTPOptions
	}
	opts.Stateless = stateless
	if opts.OnRequestSummary == nil {
		opts.OnRequestSummary = defaultRequestSummaryLogger
	}
	handler := NewHTTPHandler(server, &opts)
	mux := http.NewServeMux()
	if authCfg != nil {
		mux.Handle(
			wellKnownOAuthPath,
			auth.ProtectedResourceMetadataHandler(authCfg.ResourceMetadata),
		)
		authMiddleware := auth.RequireBearerToken(
			authCfg.TokenVerifier,
			authCfg.BearerOptions,
		)
		handler = authMiddleware(handler)
	}
	mux.Handle("/mcp", handler)
	return mux
}

func defaultRequestSummaryLogger(ctx context.Context, summary mcp.StreamableHTTPRequestSummary) {
	slog.DebugContext(
		ctx, "mcp http request",
		"method", summary.Method,
		"id", summary.RequestID.Raw(),
		"notification", summary.IsNotification,
		"response", summary.IsResponse,
	)
}

func newCommand(cfg *Config, server *mcp.Server) *cobra.Command {
	var (
		mode      string
		host      string
		port      int
		baseURL   string
		stateless bool
	)

	cmd := &cobra.Command{
		Use:   "mcp",
		Short: mcpShort,
		Long:  mcpLong,
		RunE: func(cmd *cobra.Command, args []string) error {
			if cfg.StdioOnly {
				mode = "stdio"
			}

			var err error
			ctx := cmp.Or(cmd.Context(), context.Background())

			slog.InfoContext(
				ctx, "starting MCP server",
				"mode", mode,
				"name", cfg.Implementation.Name,
				"version", cfg.Implementation.Version,
			)

			switch mode {
			case "stdio":
				cmd.SilenceUsage = true
				var stdio mcp.StdioTransport
				if cfg.StdioOptions != nil {
					stdio = *cfg.StdioOptions
				}
				t := &mcp.LoggingTransport{
					Transport: &stdio,
					Writer:    os.Stderr,
				}
				err = server.Run(ctx, t)
			case "http":
				cmd.SilenceUsage = true
				addr := net.JoinHostPort(host, strconv.Itoa(port))
				effectiveBaseURL := strings.TrimRight(cmp.Or(baseURL, "http://"+addr), "/")
				var resolvedAuth *AuthConfig
				if cfg.Auth != nil {
					resolvedAuth = resolveAuthDefaults(cfg.Auth, effectiveBaseURL)
				} else {
					slog.WarnContext(
						ctx,
						"no authentication configured; all MCP tools are exposed to any reachable client",
					)
				}
				slog.InfoContext(
					ctx, "http server configuration",
					"addr", addr,
					"url", effectiveBaseURL+"/mcp",
					"stateless", stateless,
					"auth", resolvedAuth != nil,
				)
				httpHandler := buildHTTPHandler(cfg, server, resolvedAuth, stateless)
				err = serveHTTP(ctx, addr, httpHandler)
			default:
				slog.ErrorContext(
					ctx, "invalid mode",
					"mode", mode, "valid_modes", "stdio, http",
				)
				return fmt.Errorf("invalid mode %q (valid modes: stdio, http)", mode)
			}

			if err != nil {
				slog.ErrorContext(
					ctx, "starting server failed",
					"error", err, "mode", mode,
				)
				return err
			}
			return nil
		},
	}

	if !cfg.StdioOnly {
		cmd.Flags().StringVarP(&mode, "mode", "m", "stdio", modeUsage)
		cmd.Flags().StringVar(&host, "host", "127.0.0.1", hostUsage)
		cmd.Flags().IntVarP(&port, "port", "p", 8216, portUsage)
		cmd.Flags().StringVarP(&baseURL, "baseUrl", "b", "", baseURLUsage)
		cmd.Flags().BoolVar(&stateless, "stateless", true, statelessUsage)
	}

	return cmd
}

func serveHTTP(ctx context.Context, addr string, handler http.Handler) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: defaultReadHeaderTime,
	}

	stop := context.AfterFunc(ctx, func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultShutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	})
	defer stop()

	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
		return nil
	}
	return err
}

func resolveAuthDefaults(src *AuthConfig, baseURL string) *AuthConfig {
	resolved := *src
	var bearerOpts auth.RequireBearerTokenOptions
	if src.BearerOptions != nil {
		bearerOpts = *src.BearerOptions
	}

	baseURL = strings.TrimRight(baseURL, "/")
	bearerOpts.ResourceMetadataURL = cmp.Or(bearerOpts.ResourceMetadataURL, baseURL+wellKnownOAuthPath)
	resolved.BearerOptions = &bearerOpts

	if resolved.ResourceMetadata == nil {
		resolved.ResourceMetadata = &oauthex.ProtectedResourceMetadata{
			Resource:             baseURL + "/mcp",
			AuthorizationServers: resolved.AuthorizationServers,
			ScopesSupported:      bearerOpts.Scopes,
		}
	}
	return &resolved
}
