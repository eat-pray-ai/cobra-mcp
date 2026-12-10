// Copyright 2026 eat-pray-ai & OpenWaygate
// SPDX-License-Identifier: Apache-2.0

package cobramcp

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

func mockVerifier() auth.TokenVerifier {
	return func(ctx context.Context, token string, req *http.Request) (*auth.TokenInfo, error) {
		switch token {
		case "valid-token":
			return &auth.TokenInfo{
				Scopes:     []string{"read"},
				Expiration: time.Now().Add(time.Hour),
				UserID:     "user-123",
				Extra:      map[string]any{"access_token": token},
			}, nil
		case "session-bound-token":
			return &auth.TokenInfo{
				Scopes: []string{"read"},
				UserID: "user-123",
			}, nil
		case "slightly-expired-token":
			return &auth.TokenInfo{
				Scopes:     []string{"read"},
				Expiration: time.Now().Add(-2 * time.Second),
				UserID:     "user-123",
			}, nil
		}
		return nil, auth.ErrInvalidToken
	}
}

func testImpl() *mcp.Implementation {
	return &mcp.Implementation{
		Name:        "test-app",
		Title:       "Test App",
		Description: "Test MCP server",
		Version:     "1.0.0",
		WebsiteURL:  "https://example.com",
	}
}

func TestServerAndCommand(t *testing.T) {
	cfg := &Config{
		Implementation: testImpl(),
		ServerOptions:  &mcp.ServerOptions{Instructions: "test instructions"},
	}
	server, cmd := ServerAndCommand(cfg)

	if server == nil {
		t.Fatal("expected non-nil server")
	}
	if cmd == nil {
		t.Fatal("expected non-nil command")
	}
	if cmd.Use != "mcp" {
		t.Errorf("cmd.Use = %q, want %q", cmd.Use, "mcp")
	}
}

func TestServerAndCommand_InvalidConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "nil config",
			cfg:  nil,
		},
		{
			name: "nil implementation",
			cfg:  &Config{},
		},
		{
			name: "auth without token verifier",
			cfg: &Config{
				Implementation: testImpl(),
				Auth:           &AuthConfig{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic")
				}
			}()
			ServerAndCommand(tt.cfg)
		})
	}
}

func TestNewServer(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
	}{
		{
			name: "defaults",
			cfg:  &Config{Implementation: &mcp.Implementation{Name: "s", Version: "1.0.0"}},
		},
		{
			name: "custom server options",
			cfg: &Config{
				Implementation: &mcp.Implementation{Name: "s", Version: "1.0.0"},
				ServerOptions: &mcp.ServerOptions{
					Instructions:              "custom",
					PageSize:                  50,
					KeepAlive:                 5 * time.Second,
					KeepAliveFailureThreshold: 3,
					SupportedProtocolVersions: []string{"2026-07-28", "2025-11-25"},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newServer(tt.cfg)
			if server == nil {
				t.Fatal("expected non-nil server")
			}
		})
	}
}

func TestNewServer_DiscoverMetadataCapabilitiesAndCacheable(t *testing.T) {
	ctx := t.Context()
	cfg := &Config{
		Implementation: testImpl(),
		ServerOptions: &mcp.ServerOptions{
			Instructions: "use carefully",
			SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
				if c.TTLMs == 0 {
					c.TTLMs = 30_000
				}
				c.CacheScope = "private"
			},
		},
	}
	server := newServer(cfg)
	mcp.AddTool(server, &mcp.Tool{Name: "ping"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
	})

	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := server.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	defer func() { _ = cs.Close() }()

	info := cs.InitializeResult().ServerInfo
	if info.Title != "Test App" {
		t.Errorf("ServerInfo.Title = %q, want %q", info.Title, "Test App")
	}
	if info.Description != "Test MCP server" {
		t.Errorf("ServerInfo.Description = %q, want %q", info.Description, "Test MCP server")
	}
	if info.WebsiteURL != "https://example.com" {
		t.Errorf("ServerInfo.WebsiteURL = %q, want %q", info.WebsiteURL, "https://example.com")
	}

	discover, err := cs.Discover(ctx, nil)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	capsJSON, err := json.Marshal(discover.Capabilities)
	if err != nil {
		t.Fatalf("marshal capabilities: %v", err)
	}
	var capsMap map[string]any
	if err := json.Unmarshal(capsJSON, &capsMap); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if _, hasLogging := capsMap["logging"]; hasLogging {
		t.Errorf("expected deprecated logging capability to be omitted by default, got %s", capsJSON)
	}
	if discover.Capabilities.Tools == nil {
		t.Fatal("expected tools capability to be inferred")
	}
	if discover.TTLMs != 30_000 {
		t.Errorf("discover.TTLMs = %d, want 30000", discover.TTLMs)
	}
	if discover.CacheScope != "private" {
		t.Errorf("discover.CacheScope = %q, want %q", discover.CacheScope, "private")
	}

	toolsRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if toolsRes.TTLMs != 30_000 {
		t.Errorf("toolsRes.TTLMs = %d, want 30000", toolsRes.TTLMs)
	}
	if toolsRes.CacheScope != "private" {
		t.Errorf("toolsRes.CacheScope = %q, want %q", toolsRes.CacheScope, "private")
	}
}

func TestNewCommand_Flags(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]string
		wantMode  string
		wantHost  string
		wantPort  int
		wantBase  string
		wantSL    bool
	}{
		{
			name:     "defaults",
			wantMode: "stdio",
			wantHost: "127.0.0.1",
			wantPort: 8216,
			wantBase: "",
			wantSL:   true,
		},
		{
			name:      "overridden",
			overrides: map[string]string{"host": "0.0.0.0", "port": "9000", "stateless": "false"},
			wantMode:  "stdio",
			wantHost:  "0.0.0.0",
			wantPort:  9000,
			wantBase:  "",
			wantSL:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"}}
			cmd := newCommand(cfg, newServer(cfg))

			for k, v := range tt.overrides {
				if err := cmd.Flags().Set(k, v); err != nil {
					t.Fatalf("setting flag %q: %v", k, err)
				}
			}

			mode, _ := cmd.Flags().GetString("mode")
			host, _ := cmd.Flags().GetString("host")
			port, _ := cmd.Flags().GetInt("port")
			baseURL, _ := cmd.Flags().GetString("baseUrl")
			stateless, _ := cmd.Flags().GetBool("stateless")

			if mode != tt.wantMode {
				t.Errorf("mode = %q, want %q", mode, tt.wantMode)
			}
			if host != tt.wantHost {
				t.Errorf("host = %q, want %q", host, tt.wantHost)
			}
			if port != tt.wantPort {
				t.Errorf("port = %d, want %d", port, tt.wantPort)
			}
			if baseURL != tt.wantBase {
				t.Errorf("baseUrl = %q, want %q", baseURL, tt.wantBase)
			}
			if stateless != tt.wantSL {
				t.Errorf("stateless = %v, want %v", stateless, tt.wantSL)
			}
		})
	}
}

func TestStdioOnly(t *testing.T) {
	cfg := &Config{
		Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"},
		StdioOptions:   &mcp.StdioTransport{MaxLineLength: 1 << 20},
		StdioOnly:      true,
	}
	server, cmd := ServerAndCommand(cfg)

	if server == nil {
		t.Fatal("expected non-nil server")
	}

	httpFlags := []string{"mode", "host", "port", "baseUrl", "stateless"}
	for _, name := range httpFlags {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("flag %q should not be registered in StdioOnly mode", name)
		}
	}
}

func TestNewCommand_InvalidMode(t *testing.T) {
	_, cmd := ServerAndCommand(&Config{Implementation: testImpl()})
	cmd.SetArgs([]string{"--mode", "invalid"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true

	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("expected error for invalid mode")
	}
}

func TestResolveAuthDefaults(t *testing.T) {
	tests := []struct {
		name            string
		auth            *AuthConfig
		baseURL         string
		wantMetaURL     string
		wantResource    string
		wantAuthServers []string
		wantPreset      bool
	}{
		{
			name: "derives metadata without mutating input",
			auth: &AuthConfig{
				BearerOptions: &auth.RequireBearerTokenOptions{
					Scopes:                 []string{"read", "write"},
					ClockSkew:              5 * time.Second,
					AllowMissingExpiration: true,
				},
				AuthorizationServers: []string{"https://auth.example.com"},
			},
			baseURL:         "http://127.0.0.1:8216",
			wantMetaURL:     "http://127.0.0.1:8216/.well-known/oauth-protected-resource",
			wantResource:    "http://127.0.0.1:8216/mcp",
			wantAuthServers: []string{"https://auth.example.com"},
		},
		{
			name: "explicit baseURL with trailing slash and nil BearerOptions",
			auth: &AuthConfig{
				AuthorizationServers: []string{"https://auth.example.com"},
			},
			baseURL:         "https://mcp.example.com/",
			wantMetaURL:     "https://mcp.example.com/.well-known/oauth-protected-resource",
			wantResource:    "https://mcp.example.com/mcp",
			wantAuthServers: []string{"https://auth.example.com"},
		},
		{
			name: "preset values not overwritten",
			auth: &AuthConfig{
				ResourceMetadata: &oauthex.ProtectedResourceMetadata{Resource: "http://custom/mcp"},
				BearerOptions: &auth.RequireBearerTokenOptions{
					ResourceMetadataURL: "http://custom/.well-known/oauth-protected-resource",
					Scopes:              []string{"read"},
				},
				TokenVerifier: mockVerifier(),
			},
			baseURL:     "http://should-not-override",
			wantMetaURL: "http://custom/.well-known/oauth-protected-resource",
			wantPreset:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origMeta := tt.auth.ResourceMetadata
			origBearer := tt.auth.BearerOptions
			var origMetaURL string
			if origBearer != nil {
				origMetaURL = origBearer.ResourceMetadataURL
			}

			got := resolveAuthDefaults(tt.auth, tt.baseURL)

			if tt.auth.ResourceMetadata != origMeta {
				t.Error("resolveAuthDefaults mutated input ResourceMetadata")
			}
			if origBearer != nil && origBearer.ResourceMetadataURL != origMetaURL {
				t.Error("resolveAuthDefaults mutated input BearerOptions.ResourceMetadataURL")
			}

			if got.BearerOptions == nil {
				t.Fatal("expected non-nil resolved BearerOptions")
			}
			if got.BearerOptions.ResourceMetadataURL != tt.wantMetaURL {
				t.Errorf("ResourceMetadataURL = %q, want %q", got.BearerOptions.ResourceMetadataURL, tt.wantMetaURL)
			}
			if tt.wantPreset {
				if got.ResourceMetadata != origMeta {
					t.Error("ResourceMetadata was overwritten")
				}
				return
			}
			if got.ResourceMetadata == nil {
				t.Fatal("expected ResourceMetadata to be auto-constructed")
			}
			if got.ResourceMetadata.Resource != tt.wantResource {
				t.Errorf("Resource = %q, want %q", got.ResourceMetadata.Resource, tt.wantResource)
			}
			if !slices.Equal(got.ResourceMetadata.AuthorizationServers, tt.wantAuthServers) {
				t.Errorf("AuthorizationServers = %v, want %v", got.ResourceMetadata.AuthorizationServers, tt.wantAuthServers)
			}
			if origBearer != nil {
				if got.BearerOptions.ClockSkew != origBearer.ClockSkew {
					t.Errorf("ClockSkew = %v, want %v", got.BearerOptions.ClockSkew, origBearer.ClockSkew)
				}
				if got.BearerOptions.AllowMissingExpiration != origBearer.AllowMissingExpiration {
					t.Errorf("AllowMissingExpiration = %v, want %v", got.BearerOptions.AllowMissingExpiration, origBearer.AllowMissingExpiration)
				}
			}
		})
	}
}

func authConfig(opts *auth.RequireBearerTokenOptions) *AuthConfig {
	if opts == nil {
		opts = &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: "http://localhost:8216/.well-known/oauth-protected-resource",
			Scopes:              []string{"read"},
		}
	}
	return &AuthConfig{
		ResourceMetadata: &oauthex.ProtectedResourceMetadata{
			Resource:             "http://localhost:8216/mcp",
			AuthorizationServers: []string{"https://accounts.google.com"},
			ScopesSupported:      []string{"read"},
		},
		TokenVerifier: mockVerifier(),
		BearerOptions: opts,
	}
}

func TestHTTPMode_Auth(t *testing.T) {
	tests := []struct {
		name       string
		auth       *AuthConfig
		method     string
		path       string
		token      string
		wantStatus int
		checkBody  func(t *testing.T, rr *httptest.ResponseRecorder)
	}{
		{
			name:       "no auth config allows requests",
			auth:       nil,
			method:     "POST",
			path:       "/mcp",
			wantStatus: -1, // any non-401
		},
		{
			name:       "unauthenticated returns 401",
			auth:       authConfig(nil),
			method:     "POST",
			path:       "/mcp",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "invalid token returns 401",
			auth:       authConfig(nil),
			method:     "POST",
			path:       "/mcp",
			token:      "invalid-token",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "valid token passes",
			auth:       authConfig(nil),
			method:     "POST",
			path:       "/mcp",
			token:      "valid-token",
			wantStatus: -1, // any non-401
		},
		{
			name: "AllowMissingExpiration accepts session-bound token",
			auth: authConfig(&auth.RequireBearerTokenOptions{
				ResourceMetadataURL:    "http://localhost:8216/.well-known/oauth-protected-resource",
				Scopes:                 []string{"read"},
				AllowMissingExpiration: true,
			}),
			method:     "POST",
			path:       "/mcp",
			token:      "session-bound-token",
			wantStatus: -1,
		},
		{
			name: "ClockSkew tolerates slightly expired token",
			auth: authConfig(&auth.RequireBearerTokenOptions{
				ResourceMetadataURL: "http://localhost:8216/.well-known/oauth-protected-resource",
				Scopes:              []string{"read"},
				ClockSkew:           10 * time.Second,
			}),
			method:     "POST",
			path:       "/mcp",
			token:      "slightly-expired-token",
			wantStatus: -1,
		},
		{
			name:       "metadata endpoint returns resource info",
			auth:       authConfig(nil),
			method:     "GET",
			path:       "/.well-known/oauth-protected-resource",
			wantStatus: http.StatusOK,
			checkBody: func(t *testing.T, rr *httptest.ResponseRecorder) {
				var got oauthex.ProtectedResourceMetadata
				if err := json.UnmarshalRead(rr.Body, &got); err != nil {
					t.Fatalf("failed to decode metadata: %v", err)
				}
				if got.Resource != "http://localhost:8216/mcp" {
					t.Errorf("resource = %q, want %q", got.Resource, "http://localhost:8216/mcp")
				}
				if len(got.AuthorizationServers) != 1 || got.AuthorizationServers[0] != "https://accounts.google.com" {
					t.Errorf("authorization_servers = %v", got.AuthorizationServers)
				}
			},
		},
		{
			name:       "no auth does not serve well-known",
			auth:       nil,
			method:     "GET",
			path:       "/.well-known/oauth-protected-resource",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "no auth rejects non-mcp path",
			auth:       nil,
			method:     "POST",
			path:       "/other",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{
				Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"},
				Auth:           tt.auth,
			}
			server := newServer(cfg)
			mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(ctx context.Context, req *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
			})
			handler := buildHTTPHandler(cfg, server, tt.auth, false)

			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			switch tt.wantStatus {
			case -1: // not 401
				if rr.Code == http.StatusUnauthorized {
					t.Errorf("got 401, expected non-401")
				}
			default:
				if rr.Code != tt.wantStatus {
					t.Errorf("status = %d, want %d", rr.Code, tt.wantStatus)
				}
			}

			if tt.checkBody != nil {
				tt.checkBody(t, rr)
			}
		})
	}
}

func TestHTTPMode_Stateless(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		body       string
		wantStatus int
		noSession  bool
	}{
		{
			name:       "GET rejected",
			method:     "GET",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "DELETE rejected",
			method:     "DELETE",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "POST accepted",
			method:     "POST",
			body:       `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
			wantStatus: http.StatusOK,
		},
		{
			name:       "no session header on POST",
			method:     "POST",
			body:       `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
			wantStatus: http.StatusOK,
			noSession:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"}}
			server := newServer(cfg)
			mcp.AddTool(server, &mcp.Tool{Name: "echo"}, func(ctx context.Context, req *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
			})
			handler := buildHTTPHandler(cfg, server, nil, true)

			var req *http.Request
			if tt.body != "" {
				req = httptest.NewRequestWithContext(t.Context(), tt.method, "/mcp", bytes.NewBufferString(tt.body))
			} else {
				req = httptest.NewRequestWithContext(t.Context(), tt.method, "/mcp", nil)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if rr.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d (body: %s)", rr.Code, tt.wantStatus, rr.Body.String())
			}
			if tt.noSession {
				if sid := rr.Header().Get("Mcp-Session-Id"); sid != "" {
					t.Errorf("expected no Mcp-Session-Id, got %q", sid)
				}
			}
		})
	}
}

func TestBuildHTTPHandler_HTTPOptions(t *testing.T) {
	tests := []struct {
		name       string
		opts       *mcp.StreamableHTTPOptions
		stateless  bool
		method     string
		wantStatus int
	}{
		{
			name:       "custom options with stateless override",
			opts:       &mcp.StreamableHTTPOptions{MaxRequestBodyBytes: 1024, StreamKeepAlive: 15 * time.Second},
			stateless:  true,
			method:     "GET",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "stateless flag overrides HTTPOptions.Stateless=false",
			opts:       &mcp.StreamableHTTPOptions{Stateless: false},
			stateless:  true,
			method:     "GET",
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "nil options defaults work",
			opts:       nil,
			stateless:  true,
			method:     "DELETE",
			wantStatus: http.StatusMethodNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{
				Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"},
				HTTPOptions:    tt.opts,
			}
			server := newServer(cfg)
			handler := buildHTTPHandler(cfg, server, nil, tt.stateless)

			req := httptest.NewRequestWithContext(t.Context(), tt.method, "/mcp", nil)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)

			if rr.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rr.Code, tt.wantStatus)
			}
		})
	}
}

func TestBuildHTTPHandler_OnRequestSummary(t *testing.T) {
	var seen atomic.Pointer[mcp.StreamableHTTPRequestSummary]
	cfg := &Config{
		Implementation: &mcp.Implementation{Name: "test", Version: "0.1.0"},
		HTTPOptions: &mcp.StreamableHTTPOptions{
			OnRequestSummary: func(_ context.Context, summary mcp.StreamableHTTPRequestSummary) {
				seen.Store(new(summary))
			},
		},
	}
	server := newServer(cfg)
	handler := buildHTTPHandler(cfg, server, nil, true)

	body := `{"jsonrpc":"2.0","id":42,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	got := seen.Load()
	if got == nil {
		t.Fatal("expected OnRequestSummary to be called")
	}
	if got.Method != "initialize" {
		t.Errorf("summary.Method = %q, want %q", got.Method, "initialize")
	}
	if got.RequestID.Raw() != int64(42) {
		t.Errorf("summary.RequestID = %v, want 42", got.RequestID.Raw())
	}
}

func TestServeHTTP_GracefulShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveHTTP(ctx, "127.0.0.1:0", http.NewServeMux())
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serveHTTP returned error on cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serveHTTP did not shut down after context cancel")
	}
}
