package playground

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
)

type fakeToolRuntime struct {
	resolved     []ResolvedTool
	resolveErr   error
	executeFn    func(ctx context.Context, tool ResolvedTool, args json.RawMessage) (ToolCallOutcome, error)
	executeCalls int
}

func (f *fakeToolRuntime) ResolveTools(_ context.Context, _ Caller, _, _ []string, _ string) ([]ResolvedTool, error) {
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return f.resolved, nil
}

func (f *fakeToolRuntime) ExecuteTool(ctx context.Context, tool ResolvedTool, args json.RawMessage) (ToolCallOutcome, error) {
	f.executeCalls++
	if f.executeFn != nil {
		return f.executeFn(ctx, tool, args)
	}
	return ToolCallOutcome{
		Valid:    true,
		Executed: true,
		Status:   "succeeded",
		Content:  []upstream.ToolContent{{Type: "text", Text: `{"ok":true}`}},
	}, nil
}

func TestPlaygroundMCPRequestValidation(t *testing.T) {
	t.Parallel()
	id1 := ids.New()
	id2 := ids.New()

	for _, tc := range []struct {
		name, fields string
		field        string
	}{
		{"valid mcp_servers validate", `"input":"hi","mcp_servers":["` + id1 + `"],"tool_execution_mode":"validate"`, ""},
		{"valid toolsets live with limits", `"input":"hi","toolsets":["` + id1 + `"],"tool_execution_mode":"live","run_limits":{"max_iterations":4,"max_tool_calls":8,"max_duration_seconds":60}`, ""},
		{"raw with mcp_servers rejected", `"request":{},"mcp_servers":["` + id1 + `"]`, "request"},
		{"raw with toolsets rejected", `"request":{},"toolsets":["` + id1 + `"]`, "request"},
		{"raw with tool_execution_mode rejected", `"request":{},"tool_execution_mode":"live"`, "request"},
		{"raw with run_limits rejected", `"request":{},"run_limits":{"max_iterations":2}`, "request"},
		{"raw with approved_tools rejected", `"request":{},"approved_tools":["create_ticket"]`, "request"},
		{"invalid mcp_server uuid", `"input":"hi","mcp_servers":["not-a-uuid"]`, "mcp_servers"},
		{"duplicate mcp_server uuid", `"input":"hi","mcp_servers":["` + id1 + `","` + id1 + `"]`, "mcp_servers"},
		{"duplicate toolset uuid", `"input":"hi","toolsets":["` + id2 + `","` + id2 + `"]`, "toolsets"},
		{"invalid execution mode", `"input":"hi","mcp_servers":["` + id1 + `"],"tool_execution_mode":"auto"`, "tool_execution_mode"},
		{"max_iterations too high", `"input":"hi","mcp_servers":["` + id1 + `"],"run_limits":{"max_iterations":17}`, "run_limits"},
		{"max_tool_calls too high", `"input":"hi","mcp_servers":["` + id1 + `"],"run_limits":{"max_tool_calls":33}`, "run_limits"},
		{"max_duration_seconds too high", `"input":"hi","mcp_servers":["` + id1 + `"],"run_limits":{"max_duration_seconds":121}`, "run_limits"},
		{"duplicate inline tool names", `"input":"hi","tools":[{"name":"dup","input_schema":{"type":"object"}},{"name":"dup","input_schema":{"type":"object"}}]`, "tools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var in request
			if err := json.Unmarshal([]byte(`{"model":"route",`+tc.fields+`}`), &in); err != nil {
				t.Fatal(err)
			}
			err := in.validate(false)
			if tc.field == "" && err == nil {
				return
			}
			if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != tc.field || tc.field == "" {
				t.Fatalf("validation %v want 422 field %q", err, tc.field)
			}
		})
	}
}

func TestMergeAndCheckToolsRejectsDuplicatesAcrossSources(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)
	_, _, err := mergeAndCheckTools(
		[]tool{{Name: "search", InputSchema: schema}},
		[]ResolvedTool{{Name: "search", InputSchema: schema, SourceType: "mcp_server"}},
	)
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != "tools" {
		t.Fatalf("expected 422 duplicate tool error, got %v", err)
	}

	_, _, err = mergeAndCheckTools(
		nil,
		[]ResolvedTool{
			{Name: "lookup", InputSchema: schema, SourceType: "mcp_server"},
			{Name: "lookup", InputSchema: schema, SourceType: "toolset"},
		},
	)
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != 422 || p.Field != "tools" {
		t.Fatalf("expected 422 duplicate across MCP sources, got %v", err)
	}
}

func TestPlaygroundToolLoopValidateMode(t *testing.T) {
	t.Parallel()
	weatherSchema := json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"],"additionalProperties":false}`)
	rt := &fakeToolRuntime{}
	runner := New(nil, 1<<20).WithTools(rt)
	mode := ToolModeValidate
	in := request{
		Model:             "support-chat",
		Input:             "Check weather in Tokyo and Paris",
		MCPServers:        []string{ids.New()},
		ToolExecutionMode: &mode,
	}
	resolved := map[string]ResolvedTool{
		"get_weather": {
			Name:           "get_weather",
			UpstreamName:   "get_weather",
			InputSchema:    weatherSchema,
			SourceType:     "mcp_server",
			SourceID:       in.MCPServers[0],
			SourceName:     "Weather MCP",
			ServerID:       in.MCPServers[0],
			ServerName:     "Weather MCP",
			Classification: "read_only",
		},
	}
	parsed, err := in.parse("generation", "unary", nil, tool{Name: "get_weather", InputSchema: weatherSchema})
	if err != nil {
		t.Fatal(err)
	}

	turns := 0
	loop, err := runner.runToolLoop(context.Background(), in, parsed, resolved, false, func(_ context.Context, _ kernel.ParsedRequest, _ func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
		turns++
		return &kernel.Outcome{
			Completion: &wire.Completion{
				FinishReason: "tool_calls",
				ToolCalls: []wire.ToolCall{
					{ID: "call_1", Name: "get_weather", Arguments: `{"city":"Tokyo"}`},
					{ID: "call_2", Name: "get_weather", Arguments: `{"city":123}`},
				},
			},
		}, kernel.MemberTrail{ID: "req-1", Route: "support-chat"}
	}, loopHooks{})
	if err != nil {
		t.Fatal(err)
	}
	if turns != 1 {
		t.Fatalf("expected 1 turn in validate mode, got %d", turns)
	}
	if rt.executeCalls != 0 {
		t.Fatalf("expected 0 upstream calls in validate mode, got %d", rt.executeCalls)
	}
	if len(loop.toolExecutions) != 2 {
		t.Fatalf("expected 2 tool executions, got %d", len(loop.toolExecutions))
	}
	if !loop.toolExecutions[0].Valid || loop.toolExecutions[0].Status != "valid" || loop.toolExecutions[0].Executed {
		t.Fatalf("unexpected first execution: %+v", loop.toolExecutions[0])
	}
	if loop.toolExecutions[1].Valid || loop.toolExecutions[1].Status != "invalid_arguments" || len(loop.toolExecutions[1].ValidationErrors) == 0 {
		t.Fatalf("unexpected second execution: %+v", loop.toolExecutions[1])
	}
}

func TestPlaygroundToolLoopLiveReadOnlyAndApprovalGuardrail(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)
	serverID := ids.New()
	rt := &fakeToolRuntime{
		executeFn: func(_ context.Context, tool ResolvedTool, args json.RawMessage) (ToolCallOutcome, error) {
			return ToolCallOutcome{
				Valid:     true,
				Executed:  true,
				Status:    "succeeded",
				LatencyMS: 12,
				Content:   []upstream.ToolContent{{Type: "text", Text: `{"status":"open","tool":"` + tool.Name + `"}`}},
			}, nil
		},
	}
	runner := New(nil, 1<<20).WithTools(rt)
	live := ToolModeLive

	t.Run("read_only tool auto-executes multi-turn loop", func(t *testing.T) {
		in := request{Model: "support-chat", Input: "Get ticket 42", Toolsets: []string{ids.New()}, ToolExecutionMode: &live}
		resolved := map[string]ResolvedTool{
			"get_ticket": {
				Name:           "get_ticket",
				UpstreamName:   "get_ticket",
				InputSchema:    schema,
				SourceType:     "toolset",
				SourceID:       in.Toolsets[0],
				SourceName:     "Support Tools",
				ServerID:       serverID,
				ServerName:     "Tickets MCP",
				Classification: "read_only",
			},
		}
		parsed, err := in.parse("generation", "unary", nil, tool{Name: "get_ticket", InputSchema: schema})
		if err != nil {
			t.Fatal(err)
		}

		turns := 0
		loop, err := runner.runToolLoop(context.Background(), in, parsed, resolved, false, func(_ context.Context, req kernel.ParsedRequest, _ func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
			turns++
			if turns == 1 {
				return &kernel.Outcome{
					Completion: &wire.Completion{
						FinishReason: "tool_calls",
						ToolCalls:    []wire.ToolCall{{ID: "call_1", Name: "get_ticket", Arguments: `{"id":"42"}`}},
						Usage:        &wire.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
					},
				}, kernel.MemberTrail{ID: "req-live", Route: "support-chat"}
			}
			// Verify tool result was appended to the conversation transcript.
			rawMsgs := string(req.Request.Field("messages"))
			if !strings.Contains(rawMsgs, `"role":"tool"`) || !strings.Contains(rawMsgs, `\"status\":\"open\"`) {
				t.Fatalf("expected tool result in turn 2 messages, got %s", rawMsgs)
			}
			return &kernel.Outcome{
				Completion: &wire.Completion{
					FinishReason: "stop",
					OutputText:   "Ticket 42 is currently open.",
					Usage:        &wire.Usage{InputTokens: 20, OutputTokens: 8, TotalTokens: 28},
				},
			}, kernel.MemberTrail{ID: "req-live", Route: "support-chat"}
		}, loopHooks{})
		if err != nil {
			t.Fatal(err)
		}
		if turns != 2 {
			t.Fatalf("expected 2 turns, got %d", turns)
		}
		if loop.outcome.Completion.OutputText != "Ticket 42 is currently open." {
			t.Fatalf("unexpected final output: %q", loop.outcome.Completion.OutputText)
		}
		if loop.outcome.Completion.Usage.TotalTokens != 43 {
			t.Fatalf("expected aggregated total tokens 43, got %d", loop.outcome.Completion.Usage.TotalTokens)
		}
		if len(loop.toolExecutions) != 1 || loop.toolExecutions[0].Status != "succeeded" || !loop.toolExecutions[0].Executed {
			t.Fatalf("unexpected executions: %+v", loop.toolExecutions)
		}
	})

	t.Run("non-read-only tool blocks until explicitly approved", func(t *testing.T) {
		rt.executeCalls = 0
		in := request{Model: "support-chat", Input: "Delete ticket 42", MCPServers: []string{serverID}, ToolExecutionMode: &live}
		resolved := map[string]ResolvedTool{
			"delete_ticket": {
				Name:           "delete_ticket",
				UpstreamName:   "delete_ticket",
				InputSchema:    schema,
				SourceType:     "mcp_server",
				SourceID:       serverID,
				SourceName:     "Tickets MCP",
				ServerID:       serverID,
				ServerName:     "Tickets MCP",
				Classification: "approval_required",
			},
		}
		parsed, err := in.parse("generation", "unary", nil, tool{Name: "delete_ticket", InputSchema: schema})
		if err != nil {
			t.Fatal(err)
		}
		loop, err := runner.runToolLoop(context.Background(), in, parsed, resolved, false, func(_ context.Context, _ kernel.ParsedRequest, _ func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
			return &kernel.Outcome{
				Completion: &wire.Completion{
					FinishReason: "tool_calls",
					ToolCalls:    []wire.ToolCall{{ID: "call_del", Name: "delete_ticket", Arguments: `{"id":"42"}`}},
				},
			}, kernel.MemberTrail{ID: "req-block", Route: "support-chat"}
		}, loopHooks{})
		if err != nil {
			t.Fatal(err)
		}
		if rt.executeCalls != 0 {
			t.Fatalf("expected 0 executions without approval, got %d", rt.executeCalls)
		}
		if loop.outcome.Completion.FinishReason != "approval_required" {
			t.Fatalf("expected finish_reason approval_required, got %q", loop.outcome.Completion.FinishReason)
		}
		if len(loop.toolExecutions) != 1 || !loop.toolExecutions[0].RequiresApproval || loop.toolExecutions[0].Status != "approval_required" {
			t.Fatalf("unexpected approval execution record: %+v", loop.toolExecutions)
		}

		// Now re-run with explicit approval.
		in.ApprovedTools = []string{"delete_ticket"}
		turns := 0
		loop, err = runner.runToolLoop(context.Background(), in, parsed, resolved, false, func(_ context.Context, _ kernel.ParsedRequest, _ func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
			turns++
			if turns == 1 {
				return &kernel.Outcome{
					Completion: &wire.Completion{
						FinishReason: "tool_calls",
						ToolCalls:    []wire.ToolCall{{ID: "call_del", Name: "delete_ticket", Arguments: `{"id":"42"}`}},
					},
				}, kernel.MemberTrail{ID: "req-approved", Route: "support-chat"}
			}
			return &kernel.Outcome{
				Completion: &wire.Completion{FinishReason: "stop", OutputText: "Ticket 42 deleted."},
			}, kernel.MemberTrail{ID: "req-approved", Route: "support-chat"}
		}, loopHooks{})
		if err != nil {
			t.Fatal(err)
		}
		if rt.executeCalls != 1 {
			t.Fatalf("expected 1 execution after approval, got %d", rt.executeCalls)
		}
		if loop.outcome.Completion.OutputText != "Ticket 42 deleted." {
			t.Fatalf("unexpected approved output: %q", loop.outcome.Completion.OutputText)
		}
	})

	t.Run("oauth or delegation server blocked in live mode", func(t *testing.T) {
		rt.executeCalls = 0
		in := request{Model: "support-chat", Input: "List drive files", MCPServers: []string{serverID}, ToolExecutionMode: &live, ApprovedTools: []string{"list_files"}}
		resolved := map[string]ResolvedTool{
			"list_files": {
				Name:              "list_files",
				UpstreamName:      "list_files",
				InputSchema:       schema,
				SourceType:        "mcp_server",
				SourceID:          serverID,
				SourceName:        "Drive MCP",
				Classification:    "read_only",
				RequiresUserGrant: true,
			},
		}
		parsed, err := in.parse("generation", "unary", nil, tool{Name: "list_files", InputSchema: schema})
		if err != nil {
			t.Fatal(err)
		}
		loop, err := runner.runToolLoop(context.Background(), in, parsed, resolved, false, func(_ context.Context, _ kernel.ParsedRequest, _ func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
			return &kernel.Outcome{
				Completion: &wire.Completion{
					FinishReason: "tool_calls",
					ToolCalls:    []wire.ToolCall{{ID: "call_g", Name: "list_files", Arguments: `{"id":"root"}`}},
				},
			}, kernel.MemberTrail{ID: "req-grant", Route: "support-chat"}
		}, loopHooks{})
		if err != nil {
			t.Fatal(err)
		}
		if rt.executeCalls != 0 {
			t.Fatalf("expected 0 executions for grant-required server, got %d", rt.executeCalls)
		}
		if len(loop.toolExecutions) != 1 || loop.toolExecutions[0].Status != "grant_required" {
			t.Fatalf("expected grant_required status, got %+v", loop.toolExecutions)
		}
	})
}

func TestPlaygroundStreamDoneReportsInlineToolCalls(t *testing.T) {
	t.Parallel()
	frames := map[string][]string{
		"openai": {
			"data: {\"id\":\"cmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\\\"Oslo\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
			"data: [DONE]\n\n",
		},
		"anthropic": {
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"support-chat\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"get_weather\",\"input\":{}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"city\\\":\\\"Oslo\\\"}\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":2}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
		"gemini": {
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":\"call_1\",\"name\":\"get_weather\",\"args\":{\"city\":\"Oslo\"}}}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":1,\"candidatesTokenCount\":2,\"totalTokenCount\":3}}\n\n",
		},
	}
	for surface, stream := range frames {
		t.Run(surface, func(t *testing.T) {
			t.Parallel()
			in := request{
				Model:   "support-chat",
				Input:   "Weather in Oslo",
				Surface: &surface,
				Tools:   []tool{{Name: "get_weather", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			}
			parsed, err := in.parse("generation", "streaming", nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			sw := &streamWriter{w: rec, maxTotal: 1 << 20}
			err = New(nil, 1<<20).streamSingleTurn(context.Background(), in, parsed, sw, func(_ context.Context, _ kernel.ParsedRequest, emit func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
				for _, frame := range stream {
					if err := emit([]byte(frame)); err != nil {
						t.Fatal(err)
					}
				}
				return &kernel.Outcome{Completion: &wire.Completion{FinishReason: "tool_calls"}}, kernel.MemberTrail{ID: "req-s", Route: "support-chat"}
			})
			if err != nil {
				t.Fatal(err)
			}
			_, done, found := strings.Cut(rec.Body.String(), "event: done\ndata: ")
			if !found {
				t.Fatalf("no done event:\n%s", rec.Body.String())
			}
			var meta struct {
				ToolCalls []struct{ ID, Name, Arguments string } `json:"tool_calls"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(done)), &meta); err != nil {
				t.Fatal(err)
			}
			if len(meta.ToolCalls) != 1 || meta.ToolCalls[0].ID != "call_1" || meta.ToolCalls[0].Name != "get_weather" || meta.ToolCalls[0].Arguments != `{"city":"Oslo"}` {
				t.Fatalf("done tool_calls = %+v", meta.ToolCalls)
			}
		})
	}
}

func TestPlaygroundStreamFinishesWhenAToolCallIsCutShort(t *testing.T) {
	t.Parallel()
	surface := "anthropic"
	in := request{
		Model:   "support-chat",
		Input:   "Weather in Oslo",
		Surface: &surface,
		Tools:   []tool{{Name: "get_weather", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}
	parsed, err := in.parse("generation", "streaming", nil)
	if err != nil {
		t.Fatal(err)
	}
	stream := []string{
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"support-chat\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n",
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"get_weather\",\"input\":{}}}\n\n",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"city\\\":\\\"Os\"}}\n\n",
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":2}}\n\n",
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
	}
	rec := httptest.NewRecorder()
	sw := &streamWriter{w: rec, maxTotal: 1 << 20}
	err = New(nil, 1<<20).streamSingleTurn(context.Background(), in, parsed, sw, func(_ context.Context, _ kernel.ParsedRequest, emit func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
		for _, frame := range stream {
			if err := emit([]byte(frame)); err != nil {
				t.Fatal(err)
			}
		}
		return &kernel.Outcome{Completion: &wire.Completion{FinishReason: "length"}}, kernel.MemberTrail{ID: "req-s", Route: "support-chat"}
	})
	if err != nil {
		t.Fatal(err)
	}
	sse := rec.Body.String()
	_, done, found := strings.Cut(sse, "event: done\ndata: ")
	if !found || strings.Contains(sse, "event: error") {
		t.Fatalf("want a done event and no error event:\n%s", sse)
	}
	if !strings.Contains(done, `"finish_reason":"length"`) || strings.Contains(done, `"tool_calls"`) {
		t.Fatalf("done = %s", done)
	}
}

func TestPlaygroundStreamEmitsToolEventsAndDoneTrace(t *testing.T) {
	t.Parallel()
	schema := json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)
	serverID := ids.New()
	rt := &fakeToolRuntime{}
	runner := New(nil, 1<<20).WithTools(rt)
	live := ToolModeLive
	streamTrue := true
	in := request{Model: "support-chat", Input: "Weather in Oslo", Stream: &streamTrue, MCPServers: []string{serverID}, ToolExecutionMode: &live}
	resolved := map[string]ResolvedTool{
		"get_weather": {
			Name:           "get_weather",
			UpstreamName:   "get_weather",
			InputSchema:    schema,
			SourceType:     "toolset",
			SourceID:       serverID,
			SourceName:     "Weather",
			Classification: "read_only",
		},
	}
	parsed, err := in.parse("generation", "streaming", nil, tool{Name: "get_weather", InputSchema: schema})
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	sw := &streamWriter{w: rec, maxTotal: 1 << 20}
	turns := 0
	loop, err := runner.runToolLoop(context.Background(), in, parsed, resolved, true, func(_ context.Context, _ kernel.ParsedRequest, emit func([]byte) error) (*kernel.Outcome, kernel.MemberTrail) {
		turns++
		if turns == 1 {
			_ = emit([]byte("data: {\"id\":\"cmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"city\\\":\\\"Oslo\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n"))
			_ = emit([]byte("data: [DONE]\n\n"))
			return &kernel.Outcome{Completion: &wire.Completion{FinishReason: "tool_calls"}}, kernel.MemberTrail{ID: "req-s", Route: "support-chat", Elapsed: 10 * time.Millisecond}
		}
		_ = emit([]byte("data: {\"id\":\"cmpl-2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"It is sunny in Oslo.\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_ = emit([]byte("data: [DONE]\n\n"))
		return &kernel.Outcome{Completion: &wire.Completion{FinishReason: "stop", OutputText: "It is sunny in Oslo."}}, kernel.MemberTrail{ID: "req-s", Route: "support-chat", Elapsed: 20 * time.Millisecond}
	}, loopHooks{
		onFrame:      sw.emit,
		onToolCall:   sw.emitToolCall,
		onToolResult: sw.emitToolResult,
	})
	if err != nil {
		t.Fatal(err)
	}
	sw.finish(loop.trail, loop.outcome, loop.toolExecutions)

	sse := rec.Body.String()
	for _, want := range []string{"event: frame\n", "event: tool_call\n", "event: tool_result\n", "event: done\n", `"tool_executions":[`, `"get_weather"`} {
		if !strings.Contains(sse, want) {
			t.Fatalf("SSE output missing %q:\n%s", want, sse)
		}
	}
}
