// Copyright 2026 eat-pray-ai & OpenWaygate
// SPDX-License-Identifier: Apache-2.0

package cobramcp

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ctxKey struct{}

type contextAwareInput struct {
	Name string `json:"name"`
	ctx  context.Context
}

func (c *contextAwareInput) SetContext(ctx context.Context) {
	c.ctx = ctx
}

type plainInput struct {
	Name string `json:"name"`
}

type structuredOutput struct {
	Greeting string `json:"greeting"`
	Count    int    `json:"count"`
}

type recordingToolExecutionHook struct {
	before func(context.Context, string, any) error
	after  func(context.Context, string, any, error)
}

func (h recordingToolExecutionHook) BeforeTool(ctx context.Context, toolName string, input any) error {
	if h.before == nil {
		return nil
	}
	return h.before(ctx, toolName, input)
}

func (h recordingToolExecutionHook) AfterTool(ctx context.Context, toolName string, input any, err error) {
	if h.after != nil {
		h.after(ctx, toolName, input, err)
	}
}

func TestGenToolHandler(t *testing.T) {
	errBoom := errors.New("boom")

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "injects context into ContextAware input",
			run: func(t *testing.T) {
				handler := GenToolHandler(
					"test-tool",
					func(input contextAwareInput, w io.Writer) error {
						val := input.ctx.Value(ctxKey{})
						if val == nil {
							t.Error("expected context value to be set")
							return nil
						}
						if val != "injected" {
							t.Errorf("context value = %v, want 'injected'", val)
						}
						return nil
					},
				)

				ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
				result, _, err := handler(
					ctx, &mcp.CallToolRequest{}, contextAwareInput{Name: "test"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result == nil {
					t.Fatal("expected non-nil result")
				}
			},
		},
		{
			name: "injects context into pointer ContextAware input",
			run: func(t *testing.T) {
				handler := GenToolHandler(
					"test-tool",
					func(input *contextAwareInput, w io.Writer) error {
						if input == nil {
							return nil
						}
						if val := input.ctx.Value(ctxKey{}); val != "injected" {
							t.Errorf("context value = %v, want 'injected'", val)
						}
						return nil
					},
				)

				ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
				if _, _, err := handler(ctx, &mcp.CallToolRequest{}, &contextAwareInput{Name: "test"}); err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if _, _, err := handler(ctx, &mcp.CallToolRequest{}, nil); err != nil {
					t.Fatalf("handler with nil pointer returned error: %v", err)
				}
			},
		},
		{
			name: "plain input returns text content",
			run: func(t *testing.T) {
				handler := GenToolHandler(
					"test-tool",
					func(input plainInput, w io.Writer) error {
						_, _ = io.WriteString(w, "hello "+input.Name)
						return nil
					},
				)

				result, _, err := handler(
					t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "world"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result == nil {
					t.Fatal("expected non-nil result")
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if text != "hello world" {
					t.Errorf("text = %q, want %q", text, "hello world")
				}
			},
		},
		{
			name: "op error is propagated",
			run: func(t *testing.T) {
				handler := GenToolHandler(
					"test-tool",
					func(input plainInput, w io.Writer) error {
						return errBoom
					},
				)

				_, _, err := handler(
					t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "x"},
				)
				if !errors.Is(err, errBoom) {
					t.Errorf("error = %v, want %v", err, errBoom)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

func TestGenStructuredToolHandler(t *testing.T) {
	errBoom := errors.New("boom")

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "returns typed output and populates StructuredContent via AddTool",
			run: func(t *testing.T) {
				ctx := t.Context()
				server := newServer(&Config{
					Implementation: &mcp.Implementation{Name: "test", Version: "1.0.0"},
				})
				mcp.AddTool(
					server,
					&mcp.Tool{
						Name: "greet",
						InputSchema: &jsonschema.Schema{
							Type: "object",
							Properties: map[string]*jsonschema.Schema{
								"name": {Type: "string"},
							},
						},
					},
					GenStructuredToolHandler("greet", func(in plainInput) (structuredOutput, error) {
						return structuredOutput{Greeting: "hi " + in.Name, Count: 1}, nil
					}),
				)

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

				res, err := cs.CallTool(ctx, &mcp.CallToolParams{
					Name:      "greet",
					Arguments: map[string]any{"name": "world"},
				})
				if err != nil {
					t.Fatalf("CallTool: %v", err)
				}
				if res.IsError {
					t.Fatalf("unexpected tool error: %+v", res.Content)
				}
				if res.StructuredContent == nil {
					t.Fatal("expected StructuredContent to be populated")
				}
				raw, err := json.Marshal(res.StructuredContent)
				if err != nil {
					t.Fatalf("marshal structured content: %v", err)
				}
				var got structuredOutput
				if err := json.Unmarshal(raw, &got); err != nil {
					t.Fatalf("unmarshal structured content: %v", err)
				}
				if got.Greeting != "hi world" || got.Count != 1 {
					t.Errorf("got %+v, want {Greeting:hi world Count:1}", got)
				}
			},
		},
		{
			name: "injects context and runs execution hook",
			run: func(t *testing.T) {
				t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

				var events []string
				SetDefaultToolExecutionHook(recordingToolExecutionHook{
					before: func(ctx context.Context, toolName string, input any) error {
						events = append(events, "before")
						got := input.(contextAwareInput)
						if got.ctx.Value(ctxKey{}) != "injected" {
							t.Errorf("BeforeTool context value = %v, want injected", got.ctx.Value(ctxKey{}))
						}
						return nil
					},
					after: func(ctx context.Context, toolName string, input any, err error) {
						events = append(events, "after")
						if err != nil {
							t.Errorf("AfterTool err = %v, want nil", err)
						}
					},
				})

				handler := GenStructuredToolHandler(
					"struct-tool",
					func(in contextAwareInput) (structuredOutput, error) {
						events = append(events, "op")
						return structuredOutput{Greeting: in.Name, Count: 2}, nil
					},
				)

				ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
				res, out, err := handler(ctx, &mcp.CallToolRequest{}, contextAwareInput{Name: "ok"})
				if err != nil {
					t.Fatalf("handler error: %v", err)
				}
				if res != nil {
					t.Errorf("expected nil CallToolResult (let SDK populate), got %+v", res)
				}
				if out.Greeting != "ok" || out.Count != 2 {
					t.Errorf("out = %+v, want {Greeting:ok Count:2}", out)
				}
				want := []string{"before", "op", "after"}
				if !slices.Equal(events, want) {
					t.Fatalf("events = %v, want %v", events, want)
				}
			},
		},
		{
			name: "hook blocks execution",
			run: func(t *testing.T) {
				t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

				errBlocked := errors.New("blocked")
				opCalled := false
				SetDefaultToolExecutionHook(recordingToolExecutionHook{
					before: func(context.Context, string, any) error { return errBlocked },
				})

				handler := GenStructuredToolHandler(
					"struct-tool",
					func(in plainInput) (structuredOutput, error) {
						opCalled = true
						return structuredOutput{}, nil
					},
				)

				_, _, err := handler(t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "x"})
				if !errors.Is(err, errBlocked) {
					t.Fatalf("err = %v, want %v", err, errBlocked)
				}
				if opCalled {
					t.Fatal("op called after BeforeTool error")
				}
			},
		},
		{
			name: "op error is propagated",
			run: func(t *testing.T) {
				handler := GenStructuredToolHandler(
					"struct-tool",
					func(in plainInput) (structuredOutput, error) {
						return structuredOutput{}, errBoom
					},
				)

				_, _, err := handler(t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "x"})
				if !errors.Is(err, errBoom) {
					t.Errorf("err = %v, want %v", err, errBoom)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

func TestGenToolHandlerToolExecutionHook(t *testing.T) {
	t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

	var events []string
	SetDefaultToolExecutionHook(recordingToolExecutionHook{
		before: func(ctx context.Context, toolName string, input any) error {
			events = append(events, "before")
			if toolName != "test-tool" {
				t.Errorf("BeforeTool toolName = %q, want %q", toolName, "test-tool")
			}
			got, ok := input.(contextAwareInput)
			if !ok {
				t.Fatalf("BeforeTool input type = %T, want contextAwareInput", input)
			}
			if got.ctx.Value(ctxKey{}) != "injected" {
				t.Errorf("BeforeTool input context value = %v, want injected", got.ctx.Value(ctxKey{}))
			}
			return nil
		},
		after: func(ctx context.Context, toolName string, input any, err error) {
			events = append(events, "after")
			if toolName != "test-tool" {
				t.Errorf("AfterTool toolName = %q, want %q", toolName, "test-tool")
			}
			if err != nil {
				t.Errorf("AfterTool err = %v, want nil", err)
			}
		},
	})

	handler := GenToolHandler(
		"test-tool",
		func(input contextAwareInput, w io.Writer) error {
			events = append(events, "op")
			_, _ = io.WriteString(w, "ok")
			return nil
		},
	)

	ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
	result, _, err := handler(ctx, &mcp.CallToolRequest{}, contextAwareInput{Name: "x"})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	want := []string{"before", "op", "after"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestGenToolHandlerToolExecutionHookBlocksOperation(t *testing.T) {
	t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

	errBlocked := errors.New("tool blocked")
	opCalled := false
	afterCalled := false
	SetDefaultToolExecutionHook(recordingToolExecutionHook{
		before: func(context.Context, string, any) error { return errBlocked },
		after:  func(context.Context, string, any, error) { afterCalled = true },
	})

	handler := GenToolHandler(
		"test-tool",
		func(input plainInput, w io.Writer) error {
			opCalled = true
			return nil
		},
	)

	_, _, err := handler(t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "x"})
	if !errors.Is(err, errBlocked) {
		t.Fatalf("error = %v, want %v", err, errBlocked)
	}
	if opCalled {
		t.Fatal("operation was called after BeforeTool error")
	}
	if afterCalled {
		t.Fatal("AfterTool was called after BeforeTool error")
	}
}

func TestGenToolHandlerToolExecutionHookObservesOperationError(t *testing.T) {
	t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

	errBoom := errors.New("boom")
	afterCalled := false
	SetDefaultToolExecutionHook(recordingToolExecutionHook{
		after: func(ctx context.Context, toolName string, input any, err error) {
			afterCalled = true
			if !errors.Is(err, errBoom) {
				t.Errorf("AfterTool err = %v, want %v", err, errBoom)
			}
		},
	})

	handler := GenToolHandler(
		"test-tool",
		func(input plainInput, w io.Writer) error { return errBoom },
	)

	_, _, err := handler(t.Context(), &mcp.CallToolRequest{}, plainInput{Name: "x"})
	if !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want %v", err, errBoom)
	}
	if !afterCalled {
		t.Fatal("AfterTool was not called")
	}
}

func TestGenToolHandlerWithMRTR(t *testing.T) {
	errBoom := errors.New("boom")

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "op returns CallToolResult for MRTR",
			run: func(t *testing.T) {
				handler := GenToolHandlerWithMRTR(
					"test-tool",
					func(ctx context.Context, req *mcp.CallToolRequest, input plainInput, w io.Writer) (*mcp.CallToolResult, error) {
						if len(req.Params.InputResponses) == 0 {
							return &mcp.CallToolResult{
								InputRequests: mcp.InputRequestMap{
									"confirm": &mcp.ElicitParams{Message: "proceed?"},
								},
								RequestState: "state-1",
							}, nil
						}
						_, _ = io.WriteString(w, "done")
						return nil, nil
					},
				)

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "x"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result.InputRequests == nil {
					t.Fatal("expected InputRequests to be set")
				}
				if result.RequestState != "state-1" {
					t.Errorf("RequestState = %q, want %q", result.RequestState, "state-1")
				}

				result, _, err = handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "accept"},
						},
					}},
					plainInput{Name: "x"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if text != "done" {
					t.Errorf("text = %q, want %q", text, "done")
				}
			},
		},
		{
			name: "op returns nil result uses buffer",
			run: func(t *testing.T) {
				handler := GenToolHandlerWithMRTR(
					"test-tool",
					func(ctx context.Context, req *mcp.CallToolRequest, input plainInput, w io.Writer) (*mcp.CallToolResult, error) {
						_, _ = io.WriteString(w, "hello "+input.Name)
						return nil, nil
					},
				)

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "world"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if text != "hello world" {
					t.Errorf("text = %q, want %q", text, "hello world")
				}
			},
		},
		{
			name: "op error is propagated",
			run: func(t *testing.T) {
				handler := GenToolHandlerWithMRTR(
					"test-tool",
					func(ctx context.Context, req *mcp.CallToolRequest, input plainInput, w io.Writer) (*mcp.CallToolResult, error) {
						return nil, errBoom
					},
				)

				_, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "x"},
				)
				if !errors.Is(err, errBoom) {
					t.Errorf("error = %v, want %v", err, errBoom)
				}
			},
		},
		{
			name: "injects context into ContextAware input",
			run: func(t *testing.T) {
				handler := GenToolHandlerWithMRTR(
					"test-tool",
					func(ctx context.Context, req *mcp.CallToolRequest, input contextAwareInput, w io.Writer) (*mcp.CallToolResult, error) {
						val := input.ctx.Value(ctxKey{})
						if val == nil {
							t.Error("expected context value to be set")
							return nil, nil
						}
						if val != "injected" {
							t.Errorf("context value = %v, want 'injected'", val)
						}
						return nil, nil
					},
				)

				ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
				result, _, err := handler(
					ctx,
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					contextAwareInput{Name: "test"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result == nil {
					t.Fatal("expected non-nil result")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

func TestGenToolHandlerWithMRTRToolExecutionHook(t *testing.T) {
	t.Cleanup(func() { SetDefaultToolExecutionHook(nil) })

	var events []string
	SetDefaultToolExecutionHook(recordingToolExecutionHook{
		before: func(ctx context.Context, toolName string, input any) error {
			events = append(events, "before")
			if toolName != "test-tool" {
				t.Errorf("BeforeTool toolName = %q, want %q", toolName, "test-tool")
			}
			got, ok := input.(plainInput)
			if !ok {
				t.Fatalf("BeforeTool input type = %T, want plainInput", input)
			}
			if got.Name != "x" {
				t.Errorf("BeforeTool input name = %q, want %q", got.Name, "x")
			}
			return nil
		},
		after: func(ctx context.Context, toolName string, input any, err error) {
			events = append(events, "after")
			if err != nil {
				t.Errorf("AfterTool err = %v, want nil", err)
			}
		},
	})

	handler := GenToolHandlerWithMRTR(
		"test-tool",
		func(ctx context.Context, req *mcp.CallToolRequest, input plainInput, w io.Writer) (*mcp.CallToolResult, error) {
			events = append(events, "op")
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		},
	)

	result, _, err := handler(
		t.Context(),
		&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
		plainInput{Name: "x"},
	)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	want := []string{"before", "op", "after"}
	if !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestConfirmThen(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "first call returns elicitation request with signed RequestState",
			run: func(t *testing.T) {
				op := ConfirmThen(
					func(input plainInput) string { return "Delete " + input.Name + "?" },
					func(input plainInput, w io.Writer) error {
						_, _ = io.WriteString(w, "deleted")
						return nil
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "foo"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result.InputRequests == nil {
					t.Fatal("expected InputRequests to be set")
				}
				ep, ok := result.InputRequests["confirm"].(*mcp.ElicitParams)
				if !ok {
					t.Fatalf("InputRequests[confirm] type = %T, want *ElicitParams", result.InputRequests["confirm"])
				}
				if ep.Message != "Delete foo?" {
					t.Errorf("message = %q, want %q", ep.Message, "Delete foo?")
				}
				if result.RequestState == "" {
					t.Error("expected non-empty signed RequestState")
				}
			},
		},
		{
			name: "accept with matching signed RequestState executes operation",
			run: func(t *testing.T) {
				op := ConfirmThen(
					func(input plainInput) string { return "Confirm?" },
					func(input plainInput, w io.Writer) error {
						_, _ = io.WriteString(w, "deleted "+input.Name)
						return nil
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				first, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "bar"},
				)
				if err != nil {
					t.Fatalf("first call error: %v", err)
				}

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "accept"},
						},
						RequestState: first.RequestState,
					}},
					plainInput{Name: "bar"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if text != "deleted bar" {
					t.Errorf("text = %q, want %q", text, "deleted bar")
				}
			},
		},
		{
			name: "forged or tampered RequestState rejects without calling op",
			run: func(t *testing.T) {
				opCalled := false
				op := ConfirmThen(
					func(input plainInput) string { return "Delete " + input.Name + "?" },
					func(input plainInput, w io.Writer) error {
						opCalled = true
						return nil
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				first, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "foo"},
				)
				if err != nil {
					t.Fatalf("first call error: %v", err)
				}

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "accept"},
						},
						RequestState: first.RequestState,
					}},
					plainInput{Name: "all"},
				)
				if err != nil {
					t.Fatalf("handler error: %v", err)
				}
				if !result.IsError {
					t.Error("expected IsError for tampered input")
				}
				if opCalled {
					t.Fatal("op must not be called when input does not match signed state")
				}

				result, _, err = handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "accept"},
						},
					}},
					plainInput{Name: "foo"},
				)
				if err != nil {
					t.Fatalf("handler error: %v", err)
				}
				if !result.IsError {
					t.Error("expected IsError for missing RequestState")
				}
				if opCalled {
					t.Fatal("op must not be called without signed RequestState")
				}
			},
		},
		{
			name: "decline returns cancellation",
			run: func(t *testing.T) {
				op := ConfirmThen(
					func(input plainInput) string { return "Confirm?" },
					func(input plainInput, w io.Writer) error {
						t.Error("op should not be called on decline")
						return nil
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				first, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "baz"},
				)
				if err != nil {
					t.Fatalf("first call error: %v", err)
				}

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "decline"},
						},
						RequestState: first.RequestState,
					}},
					plainInput{Name: "baz"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if !result.IsError {
					t.Error("expected IsError to be true")
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if text != "canceled by user" {
					t.Errorf("text = %q, want %q", text, "canceled by user")
				}
			},
		},
		{
			name: "nil ElicitResult returns cancellation without panicking",
			run: func(t *testing.T) {
				op := ConfirmThen(
					func(input plainInput) string { return "Confirm?" },
					func(input plainInput, w io.Writer) error {
						t.Error("op should not be called on nil ElicitResult")
						return nil
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				first, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "baz"},
				)
				if err != nil {
					t.Fatalf("first call error: %v", err)
				}

				result, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": (*mcp.ElicitResult)(nil),
						},
						RequestState: first.RequestState,
					}},
					plainInput{Name: "baz"},
				)
				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if !result.IsError {
					t.Error("expected IsError to be true")
				}
			},
		},
		{
			name: "op error is propagated",
			run: func(t *testing.T) {
				errFail := errors.New("delete failed")
				op := ConfirmThen(
					func(input plainInput) string { return "Confirm?" },
					func(input plainInput, w io.Writer) error {
						return errFail
					},
				)
				handler := GenToolHandlerWithMRTR("test-tool", op)

				first, _, err := handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}},
					plainInput{Name: "x"},
				)
				if err != nil {
					t.Fatalf("first call error: %v", err)
				}

				_, _, err = handler(
					t.Context(),
					&mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
						InputResponses: mcp.InputResponseMap{
							"confirm": &mcp.ElicitResult{Action: "accept"},
						},
						RequestState: first.RequestState,
					}},
					plainInput{Name: "x"},
				)
				if !errors.Is(err, errFail) {
					t.Errorf("error = %v, want %v", err, errFail)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}

func TestGenPromptHandler(t *testing.T) {
	errMissing := errors.New("missing required argument: name")

	tests := []struct {
		name         string
		promptName   string
		op           func(context.Context, *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error)
		args         map[string]string
		wantErr      error
		wantMessages []*mcp.PromptMessage
	}{
		{
			name:       "success with arguments and context",
			promptName: "greet",
			op: func(ctx context.Context, req *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error) {
				if ctx.Value(ctxKey{}) != "injected" {
					t.Errorf("context value = %v, want injected", ctx.Value(ctxKey{}))
				}
				return []*mcp.PromptMessage{
					{
						Role:    "user",
						Content: &mcp.TextContent{Text: "Say hi to " + req.Params.Arguments["name"]},
					},
				}, nil
			},
			args: map[string]string{"name": "Pat"},
			wantMessages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: "Say hi to Pat"},
				},
			},
		},
		{
			name:       "multi-message conversation",
			promptName: "review",
			op: func(_ context.Context, req *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error) {
				return []*mcp.PromptMessage{
					{
						Role:    "user",
						Content: &mcp.TextContent{Text: "Review this code: " + req.Params.Arguments["code"]},
					},
					{
						Role:    "assistant",
						Content: &mcp.TextContent{Text: "I'll review the code for correctness and style."},
					},
				}, nil
			},
			args: map[string]string{"code": "fmt.Println()"},
			wantMessages: []*mcp.PromptMessage{
				{
					Role:    "user",
					Content: &mcp.TextContent{Text: "Review this code: fmt.Println()"},
				},
				{
					Role:    "assistant",
					Content: &mcp.TextContent{Text: "I'll review the code for correctness and style."},
				},
			},
		},
		{
			name:       "op returns error",
			promptName: "greet",
			op: func(_ context.Context, req *mcp.GetPromptRequest) ([]*mcp.PromptMessage, error) {
				return nil, errMissing
			},
			args:    map[string]string{},
			wantErr: errMissing,
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				handler := GenPromptHandler(tt.promptName, tt.op)
				req := &mcp.GetPromptRequest{
					Params: &mcp.GetPromptParams{
						Name:      tt.promptName,
						Arguments: tt.args,
					},
				}

				ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
				result, err := handler(ctx, req)

				if tt.wantErr != nil {
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tt.wantErr) {
						t.Errorf("error = %v, want %v", err, tt.wantErr)
					}
					if result != nil {
						t.Errorf("expected nil result on error, got %v", result)
					}
					return
				}

				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result == nil {
					t.Fatal("expected non-nil result")
				}
				if len(result.Messages) != len(tt.wantMessages) {
					t.Fatalf(
						"got %d messages, want %d",
						len(result.Messages), len(tt.wantMessages),
					)
				}
				for i, msg := range result.Messages {
					want := tt.wantMessages[i]
					if msg.Role != want.Role {
						t.Errorf("message[%d] Role = %q, want %q", i, msg.Role, want.Role)
					}
					gotText := msg.Content.(*mcp.TextContent).Text
					wantText := want.Content.(*mcp.TextContent).Text
					if gotText != wantText {
						t.Errorf("message[%d] Text = %q, want %q", i, gotText, wantText)
					}
				}
			},
		)
	}
}

func TestGenResourceHandler(t *testing.T) {
	errNotFound := errors.New("resource not found")

	tests := []struct {
		name     string
		resName  string
		mimeType string
		op       func(context.Context, *mcp.ReadResourceRequest, io.Writer) error
		uri      string
		wantErr  error
		wantText string
	}{
		{
			name:     "success with JSON output",
			resName:  "test-resource",
			mimeType: "application/json",
			op: func(ctx context.Context, req *mcp.ReadResourceRequest, w io.Writer) error {
				_, _ = io.WriteString(w, `{"uri":"`+req.Params.URI+`"}`)
				return nil
			},
			uri:      "test://example",
			wantText: `{"uri":"test://example"}`,
		},
		{
			name:     "op returns error",
			resName:  "test-resource",
			mimeType: "text/plain",
			op: func(ctx context.Context, req *mcp.ReadResourceRequest, w io.Writer) error {
				return errNotFound
			},
			uri:     "test://missing",
			wantErr: errNotFound,
		},
		{
			name:     "empty output",
			resName:  "empty-resource",
			mimeType: "text/plain",
			op: func(ctx context.Context, req *mcp.ReadResourceRequest, w io.Writer) error {
				return nil
			},
			uri:      "test://empty",
			wantText: "",
		},
	}

	for _, tt := range tests {
		t.Run(
			tt.name, func(t *testing.T) {
				handler := GenResourceHandler(tt.resName, tt.mimeType, tt.op)
				req := &mcp.ReadResourceRequest{
					Params: &mcp.ReadResourceParams{URI: tt.uri},
				}

				result, err := handler(t.Context(), req)

				if tt.wantErr != nil {
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !errors.Is(err, tt.wantErr) {
						t.Errorf("error = %v, want %v", err, tt.wantErr)
					}
					if result != nil {
						t.Errorf("expected nil result on error, got %v", result)
					}
					return
				}

				if err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if result == nil {
					t.Fatal("expected non-nil result")
				}
				if len(result.Contents) != 1 {
					t.Fatalf("expected 1 content, got %d", len(result.Contents))
				}
				c := result.Contents[0]
				if c.URI != tt.uri {
					t.Errorf("URI = %q, want %q", c.URI, tt.uri)
				}
				if c.MIMEType != tt.mimeType {
					t.Errorf("MIMEType = %q, want %q", c.MIMEType, tt.mimeType)
				}
				if c.Text != tt.wantText {
					t.Errorf("Text = %q, want %q", c.Text, tt.wantText)
				}
			},
		)
	}
}

func TestGenResourceHandler_PassesContext(t *testing.T) {
	ctx := context.WithValue(t.Context(), ctxKey{}, "injected")
	handler := GenResourceHandler(
		"test-resource", "text/plain",
		func(ctx context.Context, req *mcp.ReadResourceRequest, w io.Writer) error {
			val := ctx.Value(ctxKey{})
			if val != "injected" {
				t.Errorf("context value = %v, want injected", val)
			}
			_, _ = io.WriteString(w, "ok")
			return nil
		},
	)

	result, err := handler(ctx, &mcp.ReadResourceRequest{
		Params: &mcp.ReadResourceParams{URI: "test://ctx"},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if result.Contents[0].Text != "ok" {
		t.Errorf("Text = %q, want ok", result.Contents[0].Text)
	}
}
