// Copyright 2026 eat-pray-ai & OpenWaygate
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	cobramcp "github.com/eat-pray-ai/cobra-mcp"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
)

type HelloInput struct {
	Name string `json:"name"`
}

func hello(input HelloInput, w io.Writer) error {
	_, err := fmt.Fprintf(w, "Hello, %s!\n", input.Name)
	return err
}

var helloSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"name"},
	Properties: map[string]*jsonschema.Schema{
		"name": {
			Type: "string", Description: "Who to greet",
			Default: jsontext.Value(`"World"`),
		},
	},
}

type AddInput struct {
	A int `json:"a"`
	B int `json:"b"`
}

type AddOutput struct {
	Sum int `json:"sum"`
}

func add(input AddInput) (AddOutput, error) {
	return AddOutput{Sum: input.A + input.B}, nil
}

var addInputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"a", "b"},
	Properties: map[string]*jsonschema.Schema{
		"a": {Type: "integer", Description: "First addend"},
		"b": {Type: "integer", Description: "Second addend"},
	},
}

var addOutputSchema = &jsonschema.Schema{
	Type:     "object",
	Required: []string{"sum"},
	Properties: map[string]*jsonschema.Schema{
		"sum": {Type: "integer", Description: "Sum of a and b"},
	},
}

func version(_ context.Context, _ *mcp.ReadResourceRequest, w io.Writer) error {
	_, err := fmt.Fprintf(w, `{"version":"0.1.0"}`)
	return err
}

func review(_ context.Context, req *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error) {
	code := req.Params.Arguments["code"]
	return []*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: "Review this code:\n" + code}},
		{Role: "assistant", Content: &mcp.TextContent{Text: "I'll review for correctness and style."}},
	}, nil
}

type toolLogger struct{}

func (toolLogger) BeforeTool(ctx context.Context, toolName string, input any) error {
	slog.InfoContext(ctx, "tool starting", "tool", toolName, "input", input)
	return nil
}

func (toolLogger) AfterTool(ctx context.Context, toolName string, input any, err error) {
	if err != nil {
		slog.ErrorContext(ctx, "tool failed", "tool", toolName, "input", input, "error", err)
		return
	}
	slog.InfoContext(ctx, "tool finished", "tool", toolName)
}

var server, mcpCmd = cobramcp.ServerAndCommand(
	&cobramcp.Config{
		Implementation: &mcp.Implementation{
			Name:        "myapp",
			Title:       "My App",
			Description: "A demo CLI with MCP support",
			Version:     "0.1.0",
		},
		ServerOptions: &mcp.ServerOptions{
			Instructions: "A demo CLI with MCP support",
			SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
				if c.TTLMs == 0 {
					c.TTLMs = 60_000
				}
			},
		},
		HTTPOptions: &mcp.StreamableHTTPOptions{
			PropagateRequestCancellation: true,
			StreamKeepAlive:              30 * time.Second,
		},
	},
)

var name string

var helloCmd = &cobra.Command{
	Use:   "hello",
	Short: "Say hello",
	Run: func(cmd *cobra.Command, args []string) {
		_ = hello(HelloInput{Name: name}, cmd.OutOrStdout())
	},
}

func init() {
	helloCmd.Flags().StringVarP(&name, "name", "n", "World", "Who to greet")
	cobramcp.SetDefaultToolExecutionHook(toolLogger{})

	mcp.AddTool(
		server, &mcp.Tool{
			Name: "hello", Title: "Say hello",
			Description: "Say hello to someone by name",
			InputSchema: helloSchema,
		}, cobramcp.GenToolHandler("hello", hello),
	)

	mcp.AddTool(
		server, &mcp.Tool{
			Name: "add", Title: "Add numbers",
			Description:  "Add two integers and return structured output",
			InputSchema:  addInputSchema,
			OutputSchema: addOutputSchema,
		}, cobramcp.GenStructuredToolHandler("add", add),
	)

	server.AddResource(
		&mcp.Resource{
			URI:      "myapp://version",
			Name:     "version",
			MIMEType: "application/json",
		},
		cobramcp.GenResourceHandler("version", "application/json", version),
	)

	server.AddPrompt(
		&mcp.Prompt{
			Name:        "review",
			Description: "Review code for correctness and style",
			Arguments: []*mcp.PromptArgument{
				{Name: "code", Description: "code to review", Required: true},
			},
		},
		cobramcp.GenPromptHandler("review", review),
	)
}

func main() {
	rootCmd := &cobra.Command{Use: "myapp"}
	rootCmd.AddCommand(mcpCmd, helloCmd)

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
