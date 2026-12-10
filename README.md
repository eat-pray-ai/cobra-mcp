# cobra-mcp

[![GitHub License](https://img.shields.io/github/license/eat-pray-ai/cobra-mcp?style=flat-square)](https://github.com/eat-pray-ai/cobra-mcp?tab=Apache-2.0-1-ov-file)
[![Go Reference](https://pkg.go.dev/badge/github.com/eat-pray-ai/cobra-mcp?style=flat-square)](https://pkg.go.dev/github.com/eat-pray-ai/cobra-mcp)
[![Go Coverage](https://github.com/eat-pray-ai/cobra-mcp/wiki/coverage.svg)](https://raw.githack.com/wiki/eat-pray-ai/cobra-mcp/coverage.html)
[![GitHub Actions test Status](https://img.shields.io/github/actions/workflow/status/eat-pray-ai/cobra-mcp/test.yml?style=flat-square&logo=githubactions&label=test)](https://github.com/eat-pray-ai/cobra-mcp/actions/workflows/test.yml)
[![GitHub Release](https://img.shields.io/github/v/release/eat-pray-ai/cobra-mcp?sort=semver&style=flat-square&logo=go)](https://github.com/eat-pray-ai/cobra-mcp/releases/latest)

Bridge [Cobra](https://github.com/spf13/cobra) CLIs to [MCP](https://modelcontextprotocol.io/) servers.

Provides a configured `*mcp.Server`, a `mcp` subcommand (stdio + streamable HTTP), optional OAuth Bearer auth, and typed tool/resource/prompt handler wrappers.

## Install

```shell
go get github.com/eat-pray-ai/cobra-mcp
```

## Quick Start

See [`examples/main.go`](examples/main.go) for a complete example.

```go
server, mcpCmd := cobramcp.ServerAndCommand(&cobramcp.Config{
    Implementation: &mcp.Implementation{
        Name:    "myapp",
        Title:   "My App",
        Version: "0.1.0",
    },
    ServerOptions: &mcp.ServerOptions{
        Instructions: "A demo CLI with MCP support",
        SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
            if c.TTLMs == 0 {
                c.TTLMs = 60_000
            }
        },
    },
})

mcp.AddTool(server, &mcp.Tool{...}, cobramcp.GenToolHandler("hello", hello))
mcp.AddTool(server, &mcp.Tool{...}, cobramcp.GenStructuredToolHandler("add", add))
cobramcp.SetDefaultToolExecutionHook(myHook)

server.AddResource(&mcp.Resource{...}, cobramcp.GenResourceHandler("version", "application/json", version))
server.AddPrompt(&mcp.Prompt{...}, cobramcp.GenPromptHandler("review", review))

rootCmd.AddCommand(mcpCmd)
```

```shell
# stdio
myapp mcp

# HTTP (stateless by default)
myapp mcp --mode http --port 8080
myapp mcp --mode http --port 8080 --host 0.0.0.0
myapp mcp --mode http --port 8080 --stateless=false
myapp mcp --mode http --port 8080 --baseUrl https://mcp.example.com
```

## API

| Function | Signature | Description |
|---|---|---|
| `ServerAndCommand` | `(cfg *Config) (*mcp.Server, *cobra.Command)` | Create MCP server and `mcp` subcommand |
| `NewHTTPHandler` | `(server *mcp.Server, opts *mcp.StreamableHTTPOptions) http.Handler` | Unauthenticated streamable-HTTP handler |
| `GenToolHandler` | `[T any](name string, op func(T, io.Writer) error)` | Typed tool handler with text output |
| `GenStructuredToolHandler` | `[In, Out any](name string, op func(In) (Out, error))` | Typed tool handler with `StructuredContent` |
| `GenToolHandlerWithMRTR` | `[T any](name string, op func(context.Context, *mcp.CallToolRequest, T, io.Writer) (*mcp.CallToolResult, error))` | Typed tool handler with MRTR support |
| `ConfirmThen` | `[T any](msg func(T) string, op func(T, io.Writer) error)` | Single-round confirmation elicitation with signed `RequestState` |
| `SetDefaultToolExecutionHook` | `(hook ToolExecutionHook)` | Set or clear (`nil`) process-wide tool hook |
| `GenResourceHandler` | `(name, mimeType string, op func(context.Context, *mcp.ReadResourceRequest, io.Writer) error)` | Text resource handler |
| `GenPromptHandler` | `(name string, op func(context.Context, *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error))` | Prompt handler |

### Config

| Field | Default | Description |
|---|---|---|
| `Implementation` | required | `*mcp.Implementation` |
| `Auth` | `nil` | `*AuthConfig` (HTTP only) |
| `HTTPOptions` | `nil` | `*mcp.StreamableHTTPOptions` (`--stateless` overrides `Stateless`) |
| `StdioOptions` | `nil` | `*mcp.StdioTransport` |
| `ServerOptions` | `nil` | `*mcp.ServerOptions` |
| `StdioOnly` | `false` | Force stdio mode and omit HTTP flags |

Defaults:
- `ServerOptions.PageSize`: `100`
- `ServerOptions.Capabilities`: `&mcp.ServerCapabilities{}`
- `HTTPOptions.OnRequestSummary`: `slog.DebugContext` logger

### AuthConfig

| Field | Description |
|---|---|
| `ResourceMetadata` | `*oauthex.ProtectedResourceMetadata` served at `/.well-known/oauth-protected-resource` (auto-derived if `nil`) |
| `TokenVerifier` | `auth.TokenVerifier` (required) |
| `BearerOptions` | `*auth.RequireBearerTokenOptions` (`ResourceMetadataURL` auto-derived if empty) |
| `AuthorizationServers` | Issuer URLs for auto-derived `ResourceMetadata` |

### Interfaces

```go
type ContextAware interface {
    SetContext(context.Context)
}

type ToolExecutionHook interface {
    BeforeTool(ctx context.Context, toolName string, input any) error
    AfterTool(ctx context.Context, toolName string, input any, err error)
}
```

## License

Apache-2.0
