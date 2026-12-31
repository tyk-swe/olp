package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type parallelHarness struct {
	Host
	ToolRunner

	tools         []Tool
	checkAuthFn   func(ctx context.Context, route *routing.Route, toolsetID string) (*authority.Authority, *fault.Error)
	callFn        func(ctx context.Context, call mcp.WorkflowCall) (json.RawMessage, error)
	evidence      quota.Evidence
	monitorPeriod time.Duration
}

func (h *parallelHarness) CurrentRoute() *routing.Route {
	return &routing.Route{
		Slug:       "demo",
		RevisionID: "rev",
		Behavior:   routing.Behavior{Toolsets: []string{"ts-a", "ts-b"}},
	}
}

func (*parallelHarness) Inspection() guardeval.Inspection {
	return guardeval.Inspection{State: new(guardeval.State)}
}

func (h *parallelHarness) Evidence() quota.Evidence { return h.evidence }
func (*parallelHarness) TightenDeadline(time.Time)  {}

func (h *parallelHarness) CheckAuthority(ctx context.Context, route *routing.Route, toolsetID string) (*authority.Authority, *fault.Error) {
	if h.checkAuthFn != nil {
		return h.checkAuthFn(ctx, route, toolsetID)
	}
	return &authority.Authority{}, nil
}

func (h *parallelHarness) Resolve(context.Context, authority.Authority, *release.Release, []string) ([]Tool, error) {
	return h.tools, nil
}

func (h *parallelHarness) Call(ctx context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
	if h.callFn != nil {
		return h.callFn(ctx, call)
	}
	return json.Marshal(map[string]any{"content": []string{call.CallID}})
}

func (h *parallelHarness) newRun(tb testing.TB, family wire.Format, body string, bounds limits.WorkflowBounds, responseMCP bool) *Run {
	tb.Helper()
	parsed, err := openai.Parse(family, []byte(body))
	if err != nil {
		tb.Fatal(err)
	}
	route := h.CurrentRoute()
	engine := &Engine{
		Services:                 Services{Tools: h},
		MaxBodyBytes:             65536,
		MaxEventBytes:            65536,
		MaxResponseBytes:         65536,
		Now:                      func() time.Time { return time.Unix(created, 0) },
		authorityMonitorInterval: h.monitorPeriod,
	}
	run := &Run{
		engine:      engine,
		host:        h,
		request:     Request{Family: family, Parsed: parsed, Named: route, StartedAt: engine.Now()},
		Parsed:      parsed,
		bounds:      bounds,
		startedAt:   engine.Now(),
		id:          "run",
		tools:       h.tools,
		responseMCP: responseMCP,
	}
	return run
}

func chatCompletionForCalls(calls []wire.ToolCall) *wire.Completion {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type tc struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	wireCalls := make([]tc, len(calls))
	for i, c := range calls {
		wireCalls[i] = tc{ID: c.ID, Type: "function", Function: fn{Name: c.Name, Arguments: c.Arguments}}
	}
	body, _ := json.Marshal(map[string]any{
		"choices": []any{
			map[string]any{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role":       "assistant",
					"tool_calls": wireCalls,
				},
			},
		},
	})
	return &wire.Completion{Body: body, ToolCalls: calls}
}

func responsesCompletionForCalls(calls []wire.ToolCall) *wire.Completion {
	output := make([]map[string]any, len(calls))
	for i, c := range calls {
		output[i] = map[string]any{
			"type":      "function_call",
			"call_id":   c.ID,
			"name":      c.Name,
			"arguments": c.Arguments,
		}
	}
	body, _ := json.Marshal(map[string]any{"id": "resp_1", "output": output})
	return &wire.Completion{Body: body, ToolCalls: calls}
}

func TestParallelReadOnlyPreservesOrderAndResponseItems(t *testing.T) {
	t.Parallel()

	tools := []Tool{
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_0", Classification: "read_only"}},
		{ToolsetID: "ts-b", Definition: routing.MCPToolsetTool{Alias: "read_1", Classification: "read_only"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_2", Classification: "read_only"}},
		{ToolsetID: "ts-b", Definition: routing.MCPToolsetTool{Alias: "read_3", Classification: "read_only"}},
	}
	calls := []wire.ToolCall{
		{ID: "c0", Name: "read_0", Arguments: `{"i":0}`},
		{ID: "c1", Name: "read_1", Arguments: `{"i":1}`},
		{ID: "c2", Name: "read_2", Arguments: `{"i":2}`},
		{ID: "c3", Name: "read_3", Arguments: `{"i":3}`},
	}

	for _, family := range []wire.Format{wire.Chat, wire.Responses} {
		t.Run(string(family), func(t *testing.T) {
			t.Parallel()

			// Force reverse completion order: c3 finishes first, then c2, c1, c0.
			releaseCh := make([]chan struct{}, len(calls))
			for i := range releaseCh {
				releaseCh[i] = make(chan struct{})
			}
			var started atomic.Int32
			allStarted := make(chan struct{})

			var mu sync.Mutex
			recorded := make(map[string]mcp.WorkflowCall)
			var authChecks []string

			h := &parallelHarness{
				tools:         tools,
				monitorPeriod: 15 * time.Millisecond,
				checkAuthFn: func(_ context.Context, _ *routing.Route, toolsetID string) (*authority.Authority, *fault.Error) {
					if toolsetID != "" {
						mu.Lock()
						authChecks = append(authChecks, toolsetID)
						mu.Unlock()
					}
					return &authority.Authority{}, nil
				},
				callFn: func(ctx context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
					mu.Lock()
					recorded[call.Tool.Definition.Alias] = call
					mu.Unlock()

					if started.Add(1) == int32(len(calls)) {
						close(allStarted)
					}
					<-allStarted

					idx := call.Ordinal
					if idx < len(calls)-1 {
						select {
						case <-releaseCh[idx]:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					// Sleep briefly on the last call so at least one monitor tick fires.
					if idx == len(calls)-1 {
						time.Sleep(25 * time.Millisecond)
					}
					if idx > 0 {
						close(releaseCh[idx-1])
					}
					return json.Marshal(map[string]any{
						"content": []string{fmt.Sprintf("out-%d", idx)},
					})
				},
			}

			body := chatRequest
			completion := chatCompletionForCalls(calls)
			responseMCP := false
			if family == wire.Responses {
				body = `{"model":"demo","input":"lookup"}`
				completion = responsesCompletionForCalls(calls)
				responseMCP = true
			}

			run := h.newRun(t, family, body, limits.WorkflowBounds{}, responseMCP)
			updated, failure := run.continueTools(t.Context(), completion, 0)
			if failure != nil {
				t.Fatalf("continueTools failed: %v", failure)
			}

			// Verify deterministic ordinals and call IDs.
			for i, c := range calls {
				got := recorded[c.Name]
				wantCallID := fmt.Sprintf("run:%d:%s", i, c.ID)
				if got.Ordinal != i || got.CallID != wantCallID {
					t.Fatalf("call %s: got ordinal=%d callID=%s, want ordinal=%d callID=%s", c.Name, got.Ordinal, got.CallID, i, wantCallID)
				}
			}
			if run.ordinal != len(calls) || run.calls != len(calls) {
				t.Fatalf("run state: ordinal=%d calls=%d, want %d", run.ordinal, run.calls, len(calls))
			}

			// Verify shared monitor checked each distinct toolset ID in order (ts-a, ts-b).
			mu.Lock()
			checks := slices.Clone(authChecks)
			mu.Unlock()
			if len(checks) < 2 || checks[0] != "ts-a" || checks[1] != "ts-b" {
				t.Fatalf("expected shared authority monitor to check distinct toolsets [ts-a ts-b ...], got %v", checks)
			}

			if family == wire.Chat {
				type msg struct {
					Role    string `json:"role"`
					ID      string `json:"tool_call_id"`
					Content string `json:"content"`
				}
				var messages []msg
				if err := json.Unmarshal(updated.Field("messages"), &messages); err != nil {
					t.Fatal(err)
				}
				gotToolMsgs := messages[len(messages)-len(calls):]
				for i, c := range calls {
					wantContent := fmt.Sprintf(`{"content":["out-%d"]}`, i)
					if gotToolMsgs[i].Role != "tool" || gotToolMsgs[i].ID != c.ID || gotToolMsgs[i].Content != wantContent {
						t.Fatalf("chat message[%d] = %+v, want id=%s content=%s", i, gotToolMsgs[i], c.ID, wantContent)
					}
				}
			} else {
				type inputItem struct {
					Type   string `json:"type"`
					CallID string `json:"call_id"`
					Output string `json:"output"`
				}
				var items []inputItem
				if err := json.Unmarshal(updated.Field("input"), &items); err != nil {
					t.Fatal(err)
				}
				var outputs []inputItem
				for _, item := range items {
					if item.Type == "function_call_output" {
						outputs = append(outputs, item)
					}
				}
				if len(outputs) != len(calls) {
					t.Fatalf("got %d function_call_output items, want %d", len(outputs), len(calls))
				}
				for i, c := range calls {
					wantOutput := fmt.Sprintf(`{"content":["out-%d"]}`, i)
					if outputs[i].CallID != c.ID || outputs[i].Output != wantOutput {
						t.Fatalf("responses output[%d] = %+v, want call_id=%s output=%s", i, outputs[i], c.ID, wantOutput)
					}
				}
				if len(run.responseItems) != len(calls) {
					t.Fatalf("got %d responseItems, want %d", len(run.responseItems), len(calls))
				}
				for i, c := range calls {
					wantOutput := fmt.Sprintf(`{"content":["out-%d"]}`, i)
					if run.responseItems[i].Name != c.Name || run.responseItems[i].Output != wantOutput {
						t.Fatalf("responseItems[%d] = %+v, want name=%s output=%s", i, run.responseItems[i], c.Name, wantOutput)
					}
				}
			}
		})
	}
}

func TestMixedReadOnlyAndWriteBarriers(t *testing.T) {
	t.Parallel()

	tools := []Tool{
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_1", Classification: "read_only"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_2", Classification: "read_only"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "write_1", Classification: "write"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_3", Classification: "read_only"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "read_4", Classification: "read_only"}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "write_2", Classification: "write"}},
	}
	calls := []wire.ToolCall{
		{ID: "r1", Name: "read_1", Arguments: `{}`},
		{ID: "r2", Name: "read_2", Arguments: `{}`},
		{ID: "w1", Name: "write_1", Arguments: `{}`},
		{ID: "r3", Name: "read_3", Arguments: `{}`},
		{ID: "r4", Name: "read_4", Arguments: `{}`},
		{ID: "w2", Name: "write_2", Arguments: `{}`},
	}

	var active atomic.Int32
	var batch1Started atomic.Int32
	batch1Gate := make(chan struct{})
	var batch2Started atomic.Int32
	batch2Gate := make(chan struct{})

	var mu sync.Mutex
	var events []string
	var writeOverlapped atomic.Bool

	h := &parallelHarness{
		tools: tools,
		callFn: func(_ context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
			cur := active.Add(1)
			defer active.Add(-1)

			name := call.Tool.Definition.Alias
			mu.Lock()
			events = append(events, "start:"+name)
			mu.Unlock()

			switch name {
			case "read_1", "read_2":
				if batch1Started.Add(1) == 2 {
					close(batch1Gate)
				}
				<-batch1Gate
			case "read_3", "read_4":
				if batch2Started.Add(1) == 2 {
					close(batch2Gate)
				}
				<-batch2Gate
			case "write_1", "write_2":
				if cur != 1 {
					writeOverlapped.Store(true)
				}
				time.Sleep(15 * time.Millisecond)
				if active.Load() != 1 {
					writeOverlapped.Store(true)
				}
			}

			mu.Lock()
			events = append(events, "end:"+name)
			mu.Unlock()
			return json.Marshal(name)
		},
	}

	run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
	run.approvals = []runs.WorkflowApproval{
		{ID: "g1", CallID: "w1"},
		{ID: "g2", CallID: "w2"},
	}

	updated, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
	if failure != nil {
		t.Fatalf("continueTools failed: %v", failure)
	}
	if writeOverlapped.Load() {
		t.Fatalf("write tool overlapped with another tool call: events=%v", events)
	}

	// Verify strict barrier ordering around writes.
	idx := func(ev string) int {
		i := slices.Index(events, ev)
		if i < 0 {
			t.Fatalf("missing event %s in %v", ev, events)
		}
		return i
	}
	if idx("end:read_1") >= idx("start:write_1") || idx("end:read_2") >= idx("start:write_1") {
		t.Fatalf("write_1 started before initial read batch finished: %v", events)
	}
	if idx("end:write_1") >= idx("start:read_3") || idx("end:write_1") >= idx("start:read_4") {
		t.Fatalf("second read batch started before write_1 finished: %v", events)
	}
	if idx("end:read_3") >= idx("start:write_2") || idx("end:read_4") >= idx("start:write_2") {
		t.Fatalf("write_2 started before second read batch finished: %v", events)
	}

	type msg struct {
		ID      string `json:"tool_call_id"`
		Content string `json:"content"`
	}
	var messages []msg
	if err := json.Unmarshal(updated.Field("messages"), &messages); err != nil {
		t.Fatal(err)
	}
	got := messages[len(messages)-len(calls):]
	for i, c := range calls {
		want := fmt.Sprintf("%q", c.Name)
		if got[i].ID != c.ID || got[i].Content != want {
			t.Fatalf("message[%d] = %+v, want id=%s content=%s", i, got[i], c.ID, want)
		}
	}
}

func TestParallelReadOnlyFailureAndAuthorityRevocation(t *testing.T) {
	t.Parallel()

	t.Run("tool_error_drains_dispatched_siblings_and_returns_lowest_index", func(t *testing.T) {
		t.Parallel()

		tools := []Tool{
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r0", Classification: "read_only"}},
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r1", Classification: "read_only"}},
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r2", Classification: "read_only"}},
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r3", Classification: "read_only"}},
		}
		calls := []wire.ToolCall{
			{ID: "c0", Name: "r0", Arguments: `{}`},
			{ID: "c1", Name: "r1", Arguments: `{}`},
			{ID: "c2", Name: "r2", Arguments: `{}`},
			{ID: "c3", Name: "r3", Arguments: `{}`},
		}

		var started atomic.Int32
		allStarted := make(chan struct{})
		var siblingCompleted atomic.Int32
		failed := make(chan struct{})

		h := &parallelHarness{
			tools: tools,
			callFn: func(ctx context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
				if started.Add(1) == 4 {
					close(allStarted)
				}
				<-allStarted

				switch call.Tool.Definition.Alias {
				case "r1":
					<-failed
					return nil, &mcp.WorkflowError{Status: 502, Code: "upstream_error", Message: "err-1"}
				case "r3":
					defer close(failed)
					return nil, &mcp.WorkflowError{Status: 502, Code: "upstream_error", Message: "err-3"}
				}
				<-failed
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(20 * time.Millisecond):
					siblingCompleted.Add(1)
					return json.RawMessage(`"ok"`), nil
				}
			},
		}

		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		if failure == nil {
			t.Fatal("expected error from failing tool call")
		}
		if failure.Code != "upstream_error" || failure.Message != "err-1" {
			t.Fatalf("got error %+v, want lowest-index tool error err-1", failure)
		}
		if siblingCompleted.Load() != 2 {
			t.Fatalf("expected 2 dispatched siblings to complete, got %d", siblingCompleted.Load())
		}
	})

	t.Run("authority_revocation_cancels_batch", func(t *testing.T) {
		t.Parallel()

		tools := []Tool{
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r0", Classification: "read_only"}},
			{ToolsetID: "ts-b", Definition: routing.MCPToolsetTool{Alias: "r1", Classification: "read_only"}},
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r2", Classification: "read_only"}},
		}
		calls := []wire.ToolCall{
			{ID: "c0", Name: "r0", Arguments: `{}`},
			{ID: "c1", Name: "r1", Arguments: `{}`},
			{ID: "c2", Name: "r2", Arguments: `{}`},
		}

		var canceledCount atomic.Int32
		h := &parallelHarness{
			tools:         tools,
			monitorPeriod: 10 * time.Millisecond,
			checkAuthFn: func(_ context.Context, _ *routing.Route, toolsetID string) (*authority.Authority, *fault.Error) {
				if toolsetID == "ts-b" {
					return nil, fault.PermissionError("key_revoked", "API key authority revoked.")
				}
				return &authority.Authority{}, nil
			},
			callFn: func(ctx context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				<-ctx.Done()
				canceledCount.Add(1)
				return nil, ctx.Err()
			},
		}

		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		if failure == nil || failure.Code != "key_revoked" {
			t.Fatalf("got error %+v, want key_revoked authority error", failure)
		}
		if canceledCount.Load() != 3 {
			t.Fatalf("expected all 3 calls to be canceled on authority revocation, got %d", canceledCount.Load())
		}
	})
}

func TestCumulativeMaxRunCostRejectsBeforeDispatch(t *testing.T) {
	t.Parallel()

	one := "1"
	zero := "0"
	tools := []Tool{
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r0", Classification: "read_only", UnitPrice: &one}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r1", Classification: "read_only", UnitPrice: &one}},
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "r2", Classification: "read_only", UnitPrice: &one}},
		{Definition: routing.MCPToolsetTool{Alias: recoveryToolName, Name: recoveryToolName, Classification: "read_only", UnitPrice: &zero}},
	}

	t.Run("cumulative_cost_exceeds_limit", func(t *testing.T) {
		t.Parallel()
		var dispatched atomic.Int32
		h := &parallelHarness{
			tools: tools,
			callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				dispatched.Add(1)
				return json.RawMessage(`"ok"`), nil
			},
		}
		calls := []wire.ToolCall{
			{ID: "c0", Name: "r0", Arguments: `{}`},
			{ID: "c1", Name: "r1", Arguments: `{}`},
			{ID: "c2", Name: "r2", Arguments: `{}`},
		}
		maxCost := "2"
		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{MaxRunCost: &maxCost}, false)
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		if failure == nil || failure.Code != "run_cost_limit" {
			t.Fatalf("got error %+v, want run_cost_limit", failure)
		}
		if dispatched.Load() != 0 {
			t.Fatalf("dispatched %d calls despite cumulative cost exceeding MaxRunCost", dispatched.Load())
		}
	})

	t.Run("duplicate_recovery_call_id_rejected_before_dispatch", func(t *testing.T) {
		t.Parallel()
		var dispatched atomic.Int32
		h := &parallelHarness{
			tools: tools,
			callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				dispatched.Add(1)
				return json.RawMessage(`"ok"`), nil
			},
		}
		calls := []wire.ToolCall{
			{ID: "r0", Name: "r0", Arguments: `{}`},
			{ID: "dup", Name: recoveryToolName, Arguments: `{"id":0}`},
			{ID: "dup", Name: recoveryToolName, Arguments: `{"id":0}`},
		}
		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		if failure == nil || failure.Code != "invalid_tool_call" {
			t.Fatalf("got error %+v, want invalid_tool_call", failure)
		}
		if dispatched.Load() != 0 {
			t.Fatalf("dispatched %d calls despite duplicate recovery call ID", dispatched.Load())
		}
	})
}

func TestParallelReadOnlyConcurrencyRegressionAndCap(t *testing.T) {
	t.Parallel()

	t.Run("five_50ms_calls_complete_concurrently", func(t *testing.T) {
		t.Parallel()
		tools := []Tool{
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only"}},
		}
		calls := make([]wire.ToolCall, 5)
		for i := range calls {
			calls[i] = wire.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "lookup", Arguments: `{}`}
		}
		h := &parallelHarness{
			tools: tools,
			callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				time.Sleep(50 * time.Millisecond)
				return json.RawMessage(`"ok"`), nil
			},
		}
		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		start := time.Now()
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		elapsed := time.Since(start)
		if failure != nil {
			t.Fatalf("continueTools failed: %v", failure)
		}
		if elapsed >= 150*time.Millisecond {
			t.Fatalf("5 x 50ms read_only calls took %v (expected < 150ms with parallel execution)", elapsed)
		}
	})

	t.Run("concurrency_is_bounded", func(t *testing.T) {
		t.Parallel()
		tools := []Tool{
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only"}},
		}
		calls := make([]wire.ToolCall, maxConcurrentReadOnlyTools+4)
		for i := range calls {
			calls[i] = wire.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "lookup", Arguments: `{}`}
		}
		var current, peak atomic.Int32
		h := &parallelHarness{
			tools: tools,
			callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				n := current.Add(1)
				for {
					prev := peak.Load()
					if n <= prev || peak.CompareAndSwap(prev, n) {
						break
					}
				}
				time.Sleep(15 * time.Millisecond)
				current.Add(-1)
				return json.RawMessage(`"ok"`), nil
			},
		}
		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		_, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0)
		if failure != nil {
			t.Fatalf("continueTools failed: %v", failure)
		}
		if got := int(peak.Load()); got <= 1 || got > maxConcurrentReadOnlyTools {
			t.Fatalf("peak concurrency = %d, want in (1, %d]", got, maxConcurrentReadOnlyTools)
		}
	})
	t.Run("server_concurrency_limit_is_respected", func(t *testing.T) {
		t.Parallel()
		tools := []Tool{
			{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only", ServerID: "s", PerKeyMaxConcurrency: 1}},
		}
		calls := make([]wire.ToolCall, 4)
		for i := range calls {
			calls[i] = wire.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "lookup", Arguments: `{}`}
		}
		var current atomic.Int32
		h := &parallelHarness{
			tools: tools,
			callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
				defer current.Add(-1)
				if current.Add(1) > 1 {
					return nil, &mcp.WorkflowError{Status: 429, Code: "tool_rate_limited", Message: "limited"}
				}
				time.Sleep(5 * time.Millisecond)
				return json.RawMessage(`"ok"`), nil
			},
		}
		run := h.newRun(t, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		if _, failure := run.continueTools(t.Context(), chatCompletionForCalls(calls), 0); failure != nil {
			t.Fatalf("continueTools failed: %v", failure)
		}
	})
}

func BenchmarkContinueTools(b *testing.B) {
	tools := []Tool{
		{ToolsetID: "ts-a", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only"}},
	}
	calls := make([]wire.ToolCall, 5)
	for i := range calls {
		calls[i] = wire.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "lookup", Arguments: `{}`}
	}
	completion := chatCompletionForCalls(calls)
	h := &parallelHarness{
		tools: tools,
		callFn: func(_ context.Context, _ mcp.WorkflowCall) (json.RawMessage, error) {
			time.Sleep(50 * time.Millisecond)
			return json.RawMessage(`"ok"`), nil
		},
	}

	b.ResetTimer()
	for range b.N {
		run := h.newRun(b, wire.Chat, chatRequest, limits.WorkflowBounds{}, false)
		if _, failure := run.continueTools(b.Context(), completion, 0); failure != nil {
			b.Fatal(failure)
		}
	}
}
