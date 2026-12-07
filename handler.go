// Copyright 2026 eat-pray-ai & OpenWaygate
// SPDX-License-Identifier: Apache-2.0

package cobramcp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"log/slog"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ContextAware receives the request context before tool execution.
type ContextAware interface {
	SetContext(context.Context)
}

// ToolExecutionHook observes or blocks generated tool handlers.
type ToolExecutionHook interface {
	BeforeTool(ctx context.Context, toolName string, input any) error
	AfterTool(ctx context.Context, toolName string, input any, err error)
}

type toolExecutionHookHolder struct {
	hook ToolExecutionHook
}

var defaultToolExecutionHook atomic.Pointer[toolExecutionHookHolder]

// SetDefaultToolExecutionHook installs or clears (nil) the process-wide tool hook.
func SetDefaultToolExecutionHook(hook ToolExecutionHook) {
	if hook == nil {
		defaultToolExecutionHook.Store(nil)
		return
	}
	defaultToolExecutionHook.Store(&toolExecutionHookHolder{hook: hook})
}

func currentToolExecutionHook() ToolExecutionHook {
	holder := defaultToolExecutionHook.Load()
	if holder == nil {
		return nil
	}
	return holder.hook
}

func requestIDAttr[P mcp.Params](req *mcp.ServerRequest[P]) slog.Attr {
	if req != nil && req.GetID().IsValid() {
		return slog.Any("request_id", req.GetID().Raw())
	}
	return slog.Attr{}
}

// GenToolHandler wraps op as a typed MCP tool handler returning text content.
func GenToolHandler[T any](
	toolName string, op func(T, io.Writer) error,
) mcp.ToolHandlerFor[T, any] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input T,
	) (*mcp.CallToolResult, any, error) {
		if ca, ok := any(&input).(ContextAware); ok {
			ca.SetContext(ctx)
		}
		hook := currentToolExecutionHook()
		if hook != nil {
			if err := hook.BeforeTool(ctx, toolName, input); err != nil {
				return nil, nil, err
			}
		}

		var writer bytes.Buffer
		err := op(input, &writer)
		if hook != nil {
			hook.AfterTool(ctx, toolName, input, err)
		}

		inputJSON, _ := json.Marshal(input)

		if err != nil {
			slog.ErrorContext(
				ctx, err.Error(),
				"tool", toolName, "input", string(inputJSON), requestIDAttr(req),
			)
			return nil, nil, err
		}

		slog.InfoContext(
			ctx, toolName,
			"input", string(inputJSON), "output_length", writer.Len(), requestIDAttr(req),
		)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: writer.String()}},
		}, nil, nil
	}
}

// GenStructuredToolHandler wraps op as a typed MCP tool handler returning structured content.
func GenStructuredToolHandler[In, Out any](
	toolName string, op func(In) (Out, error),
) mcp.ToolHandlerFor[In, Out] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input In,
	) (*mcp.CallToolResult, Out, error) {
		var zero Out
		if ca, ok := any(&input).(ContextAware); ok {
			ca.SetContext(ctx)
		}
		hook := currentToolExecutionHook()
		if hook != nil {
			if err := hook.BeforeTool(ctx, toolName, input); err != nil {
				return nil, zero, err
			}
		}

		output, err := op(input)
		if hook != nil {
			hook.AfterTool(ctx, toolName, input, err)
		}

		inputJSON, _ := json.Marshal(input)

		if err != nil {
			slog.ErrorContext(
				ctx, err.Error(),
				"tool", toolName, "input", string(inputJSON), requestIDAttr(req),
			)
			return nil, zero, err
		}

		slog.InfoContext(
			ctx, toolName,
			"input", string(inputJSON), "structured", true, requestIDAttr(req),
		)
		return nil, output, nil
	}
}

// GenToolHandlerWithMRTR wraps op as a typed MCP tool handler supporting MRTR.
// Returning (nil, nil) from op emits the buffer as text content.
func GenToolHandlerWithMRTR[T any](
	toolName string,
	op func(context.Context, *mcp.CallToolRequest, T, io.Writer) (*mcp.CallToolResult, error),
) mcp.ToolHandlerFor[T, any] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input T,
	) (*mcp.CallToolResult, any, error) {
		if ca, ok := any(&input).(ContextAware); ok {
			ca.SetContext(ctx)
		}
		hook := currentToolExecutionHook()
		if hook != nil {
			if err := hook.BeforeTool(ctx, toolName, input); err != nil {
				return nil, nil, err
			}
		}

		var writer bytes.Buffer
		result, err := op(ctx, req, input, &writer)
		if hook != nil {
			hook.AfterTool(ctx, toolName, input, err)
		}

		inputJSON, _ := json.Marshal(input)

		if err != nil {
			slog.ErrorContext(
				ctx, err.Error(),
				"tool", toolName, "input", string(inputJSON), requestIDAttr(req),
			)
			return nil, nil, err
		}

		if result != nil {
			slog.InfoContext(
				ctx, toolName,
				"input", string(inputJSON), "mrtr", true, requestIDAttr(req),
			)
			return result, nil, nil
		}

		slog.InfoContext(
			ctx, toolName,
			"input", string(inputJSON), "output_length", writer.Len(), requestIDAttr(req),
		)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: writer.String()}},
		}, nil, nil
	}
}

func signConfirmState[T any](key []byte, input T) (string, error) {
	payload, err := json.Marshal(input, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func verifyConfirmState[T any](key []byte, input T, state string) bool {
	if state == "" {
		return false
	}
	got, err := hex.DecodeString(state)
	if err != nil {
		return false
	}
	payload, err := json.Marshal(input, json.Deterministic(true))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return hmac.Equal(got, mac.Sum(nil))
}

// ConfirmThen wraps op with a single-round confirmation elicitation using an
// HMAC-signed RequestState bound to the input.
func ConfirmThen[T any](
	msg func(T) string,
	op func(T, io.Writer) error,
) func(context.Context, *mcp.CallToolRequest, T, io.Writer) (*mcp.CallToolResult, error) {
	var key [32]byte
	_, _ = rand.Read(key[:])

	return func(
		_ context.Context, req *mcp.CallToolRequest, input T, w io.Writer,
	) (*mcp.CallToolResult, error) {
		if len(req.Params.InputResponses) == 0 {
			state, err := signConfirmState(key[:], input)
			if err != nil {
				return nil, err
			}
			return &mcp.CallToolResult{
				InputRequests: mcp.InputRequestMap{
					"confirm": &mcp.ElicitParams{
						Message: msg(input),
					},
				},
				RequestState: state,
			}, nil
		}

		if !verifyConfirmState(key[:], input, req.Params.RequestState) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "invalid confirmation state"},
				},
				IsError: true,
			}, nil
		}

		resp, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult)
		if !ok || resp.Action != "accept" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "canceled by user"},
				},
				IsError: true,
			}, nil
		}

		if err := op(input, w); err != nil {
			return nil, err
		}
		return nil, nil
	}
}

// GenPromptHandler wraps op as an MCP prompt handler.
func GenPromptHandler(
	name string,
	op func(context.Context, *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error),
) mcp.PromptHandler {
	return func(
		ctx context.Context, req *mcp.GetPromptRequest,
	) (*mcp.GetPromptResult, error) {
		messages, err := op(ctx, req)
		if err != nil {
			slog.ErrorContext(ctx, err.Error(), "prompt", name, requestIDAttr(req))
			return nil, err
		}

		slog.InfoContext(ctx, "prompt get", "prompt", name, requestIDAttr(req))
		return &mcp.GetPromptResult{Messages: messages}, nil
	}
}

// GenResourceHandler wraps op as a text MCP resource handler.
func GenResourceHandler(
	name string, mimeType string,
	op func(context.Context, *mcp.ReadResourceRequest, io.Writer) error,
) mcp.ResourceHandler {
	return func(
		ctx context.Context, req *mcp.ReadResourceRequest,
	) (*mcp.ReadResourceResult, error) {
		var writer bytes.Buffer
		err := op(ctx, req, &writer)
		if err != nil {
			slog.ErrorContext(ctx, err.Error(), "uri", req.Params.URI, requestIDAttr(req))
			return nil, err
		}

		slog.InfoContext(
			ctx, "resource read", "resource", name, "uri", req.Params.URI, requestIDAttr(req),
		)
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{URI: req.Params.URI, MIMEType: mimeType, Text: writer.String()},
			},
		}, nil
	}
}
