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
	"reflect"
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

var defaultToolExecutionHook atomic.Pointer[ToolExecutionHook]

// SetDefaultToolExecutionHook installs or clears (nil) the process-wide tool hook.
func SetDefaultToolExecutionHook(hook ToolExecutionHook) {
	if hook == nil {
		defaultToolExecutionHook.Store(nil)
		return
	}
	defaultToolExecutionHook.Store(&hook)
}

func currentToolExecutionHook() ToolExecutionHook {
	if hook := defaultToolExecutionHook.Load(); hook != nil {
		return *hook
	}
	return nil
}

func requestIDAttr[P mcp.Params](req *mcp.ServerRequest[P]) slog.Attr {
	if req != nil && req.GetID().IsValid() {
		return slog.Any("request_id", req.GetID().Raw())
	}
	return slog.Attr{}
}

func injectContext[T any](ctx context.Context, input *T) {
	if ca, ok := any(input).(ContextAware); ok {
		ca.SetContext(ctx)
		return
	}
	if ca, ok := any(*input).(ContextAware); ok {
		if rv := reflect.ValueOf(*input); rv.Kind() != reflect.Pointer || !rv.IsNil() {
			ca.SetContext(ctx)
		}
	}
}

func runTool[In, Out any](
	ctx context.Context, req *mcp.CallToolRequest, toolName string, input In,
	op func(In) (Out, error),
) (Out, string, error) {
	var zero Out
	injectContext(ctx, &input)
	hook := currentToolExecutionHook()
	if hook != nil {
		if err := hook.BeforeTool(ctx, toolName, input); err != nil {
			return zero, "", err
		}
	}

	out, err := op(input)
	if hook != nil {
		hook.AfterTool(ctx, toolName, input, err)
	}

	inputJSON, _ := json.Marshal(input)
	if err != nil {
		slog.ErrorContext(
			ctx, err.Error(), "tool", toolName,
			"input", string(inputJSON), requestIDAttr(req),
		)
		return zero, "", err
	}
	return out, string(inputJSON), nil
}

// GenToolHandler wraps op as a typed MCP tool handler returning text content.
func GenToolHandler[T any](
	toolName string, op func(T, io.Writer) error,
) mcp.ToolHandlerFor[T, any] {
	return GenToolHandlerWithMRTR(
		toolName,
		func(_ context.Context, _ *mcp.CallToolRequest, input T, w io.Writer) (*mcp.CallToolResult, error) {
			return nil, op(input, w)
		},
	)
}

// GenStructuredToolHandler wraps op as a typed MCP tool handler returning structured content.
func GenStructuredToolHandler[In, Out any](
	toolName string, op func(In) (Out, error),
) mcp.ToolHandlerFor[In, Out] {
	return func(
		ctx context.Context, req *mcp.CallToolRequest, input In,
	) (*mcp.CallToolResult, Out, error) {
		output, inputJSON, err := runTool(ctx, req, toolName, input, op)
		if err != nil {
			var zero Out
			return nil, zero, err
		}

		slog.InfoContext(
			ctx, toolName, "input", inputJSON,
			"structured", true, requestIDAttr(req),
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
		var writer bytes.Buffer
		result, inputJSON, err := runTool(
			ctx, req, toolName, input,
			func(in T) (*mcp.CallToolResult, error) {
				return op(ctx, req, in, &writer)
			},
		)
		if err != nil {
			return nil, nil, err
		}

		if result != nil {
			slog.InfoContext(
				ctx, toolName, "input", inputJSON,
				"mrtr", true, requestIDAttr(req),
			)
			return result, nil, nil
		}

		slog.InfoContext(
			ctx, toolName, "input", inputJSON,
			"output_length", writer.Len(), requestIDAttr(req),
		)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: writer.String()}},
		}, nil, nil
	}
}

func confirmStateMAC[T any](key []byte, input T) ([]byte, error) {
	payload, err := json.Marshal(input, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(payload)
	return mac.Sum(nil), nil
}

func signConfirmState[T any](key []byte, input T) (string, error) {
	sum, err := confirmStateMAC(key, input)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(sum), nil
}

func verifyConfirmState[T any](key []byte, input T, state string) bool {
	if state == "" {
		return false
	}
	got, err := hex.DecodeString(state)
	if err != nil {
		return false
	}
	want, err := confirmStateMAC(key, input)
	return err == nil && hmac.Equal(got, want)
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
		if !ok || resp == nil || resp.Action != "accept" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{
					&mcp.TextContent{Text: "canceled by user"},
				},
				IsError: true,
			}, nil
		}

		return nil, op(input, w)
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
			slog.ErrorContext(
				ctx, err.Error(), "resource", name,
				"uri", req.Params.URI, requestIDAttr(req),
			)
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
