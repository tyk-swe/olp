package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const created = 1700000000
const chatRequest = `{"model":"demo","messages":[{"role":"user","content":"update"}]}`
const streamRequest = `{"model":"demo","input":"lookup","stream":true}`

type script struct {
	Host
	ToolRunner
	t           *testing.T
	replies     []string
	requests    []*wire.Request
	calls       []mcp.WorkflowCall
	store       RunStore
	evidence    quota.Evidence
	updatePrice *string
}

func (s *script) prepare(family wire.Format, body string, approval json.RawMessage) *Run {
	s.t.Helper()
	parsed, err := openai.Parse(family, []byte(body))
	if err != nil {
		s.t.Fatal(err)
	}
	route := s.CurrentRoute()
	controls, clean, controlErr := mcp.PrepareWorkflow(route, nil, parsed)
	if controlErr != nil {
		s.t.Fatal(controlErr)
	}
	engine := Engine{
		Services:     Services{Tools: s, Runs: s.store},
		MaxBodyBytes: 8192, MaxEventBytes: 8192, MaxResponseBytes: 8192,
		Now: func() time.Time { return time.Unix(created, 0) },
	}
	run, failure := engine.Prepare(s.t.Context(), s, Request{
		Family: family, Parsed: clean, Named: route, Controls: controls, StartedAt: engine.Now(), Approval: approval,
	})
	if failure != nil {
		s.t.Fatal(failure)
	}
	return run
}

func (*script) CurrentRoute() *routing.Route {
	return &routing.Route{Slug: "demo", RevisionID: "rev", Behavior: routing.Behavior{Toolsets: []string{"tools"}}}
}
func (*script) Inspection() guardeval.Inspection {
	return guardeval.Inspection{State: new(guardeval.State)}
}
func (s *script) Evidence() quota.Evidence { return s.evidence }
func (*script) TightenDeadline(time.Time)  {}
func (*script) CheckAuthority(context.Context, *routing.Route, string) (*authority.Authority, *fault.Error) {
	return &authority.Authority{}, nil
}

func (s *script) RunModel(_ context.Context, req *wire.Request, _ authority.Authority, emit func([]byte) error) Outcome {
	if len(s.requests) >= len(s.replies) {
		s.t.Fatal("unexpected model turn")
	}
	reply := s.replies[len(s.requests)]
	s.requests = append(s.requests, req)
	if req.Stream {
		completion, err := openai.StreamMetadataEvents(req.Family, req.Family, strings.NewReader(reply), 8192, "demo", true, emit, nil)
		if err != nil {
			s.t.Fatal(err)
		}
		return Outcome{Completion: completion}
	}
	completion, err := openai.DecodeChat([]byte(reply), "demo", wire.Chat)
	if err != nil {
		s.t.Fatal(err)
	}
	return Outcome{Completion: completion}
}

func (s *script) Resolve(context.Context, authority.Authority, *release.Release, []string) ([]Tool, error) {
	return []Tool{
		{ToolsetID: "tools", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only"}},
		{ToolsetID: "tools", Definition: routing.MCPToolsetTool{Alias: "update", Classification: "write", UnitPrice: s.updatePrice}},
	}, nil
}

func (s *script) Call(_ context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
	s.calls = append(s.calls, call)
	return json.Marshal(call.Tool.Definition.Alias + " result")
}

func TestWorkflowPauseEventsUseRequestedModelAndInjectedClock(t *testing.T) {
	t.Parallel()
	for family, request := range map[wire.Format]string{wire.Chat: chatRequest, wire.Responses: streamRequest} {
		host := &script{t: t}
		run := host.prepare(family, strings.Replace(request, "demo", "team/demo", 1), nil)
		run.request.Named.Slug = "team/*"
		frames, err := run.PauseFrames(&Pause{Type: "tool_approval_required", ContinuationToken: "tok"})
		if err != nil {
			t.Fatal(err)
		}
		frame, err := sse.NewDecoder(bytes.NewReader(frames), 8192).Next()
		if err != nil {
			t.Fatal(err)
		}
		var event struct {
			Created  int64
			Model    string
			Response Pause
		}
		if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
			t.Fatal(err)
		}
		if family == wire.Chat && (event.Created != created || event.Model != "team/demo") || family == wire.Responses && (event.Response.CreatedAt != created || event.Response.Model != "team/demo") {
			t.Fatalf("%s pause should use model team/demo and timestamp %d, got %s", family, created, frames)
		}
	}
}

type approvalStore struct {
	RunStore
	saved runs.WorkflowApprovalRequest
}

func (*approvalStore) Start(context.Context, authority.Authority, string, string) (string, error) {
	return "run", nil
}

func (s *approvalStore) Pause(_ context.Context, _ authority.Authority, req runs.WorkflowApprovalRequest, _ int) (string, error) {
	s.saved = req
	return "token", nil
}

func (s *approvalStore) Continue(_ context.Context, _ authority.Authority, token string, _ json.RawMessage, args map[string]json.RawMessage, _ int) (runs.WorkflowContinuation, error) {
	p := s.saved
	if token != "token" || len(p.Calls) != 1 || !bytes.Equal(args[p.Calls[0].CallID], p.Calls[0].Arguments) {
		return runs.WorkflowContinuation{}, runs.ErrApproval
	}
	call := p.Calls[0]
	return runs.WorkflowContinuation{
		RunID: p.RunID, RouteRevisionID: p.RouteRevisionID, State: p.State, StartOrdinal: 4, NextOrdinal: 9,
		Approvals: []runs.WorkflowApproval{{ID: "grant", CallID: call.CallID, Binding: runs.ApprovalBinding{ToolsetID: call.ToolsetID, ToolAlias: call.ToolAlias}}},
	}, nil
}

func TestMixedToolCallsResumeAfterApproval(t *testing.T) {
	t.Parallel()
	host := &script{t: t, store: &approvalStore{}, replies: []string{
		`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[
			{"id":"a","type":"function","function":{"name":"lookup","arguments":"{}"}},
			{"id":"b","type":"function","function":{"name":"update","arguments":"{\"x\":1}"}}
		]}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`,
	}}
	run := host.prepare(wire.Chat, chatRequest, nil)
	if failure := run.Start(t.Context(), authority.Authority{}); failure != nil {
		t.Fatal(failure)
	}
	out := run.Execute(t.Context())
	pause := out.Approval
	if out.Err != nil || pause == nil || pause.ContinuationToken != "token" || len(pause.Calls) != 1 || len(host.calls) != 0 {
		t.Fatalf("pause = %+v, error = %v, tool calls = %d", pause, out.Err, len(host.calls))
	}
	if c := pause.Calls[0]; c.ID != "b" || c.Name != "update" || string(c.Arguments) != `{"x":1}` {
		t.Fatalf("approval request = %+v", c)
	}

	approval := json.RawMessage(`{"approved":true,"continuation_token":"token","arguments":{"b":{"x":1}}}`)
	resumed := host.prepare(wire.Chat, chatRequest, approval).Execute(t.Context())
	if resumed.Err != nil || len(host.requests) != 2 || resumed.Completion == nil || resumed.Completion.OutputText != "done" || len(host.calls) != 2 {
		t.Fatalf("resume = %+v, tool calls = %d", resumed, len(host.calls))
	}
	read, write := host.calls[0], host.calls[1]
	if read.CallID != "run:4:a" || read.Ordinal != 9 || read.Approval != nil {
		t.Fatalf("lookup = %s, ordinal %d, approval %+v", read.CallID, read.Ordinal, read.Approval)
	}
	if write.CallID != "run:5:b" || write.Ordinal != 10 || write.Approval == nil || write.Approval.ID != "grant" {
		t.Fatalf("update = %s, ordinal %d, approval %+v", write.CallID, write.Ordinal, write.Approval)
	}

	type message struct {
		Role, Content string
		ID            string `json:"tool_call_id"`
	}
	var messages []message
	raw := host.requests[1].Field("messages")
	if err := json.Unmarshal(raw, &messages); err != nil {
		t.Fatal(err)
	}
	want := []message{
		{Role: "tool", ID: "a", Content: `"lookup result"`},
		{Role: "tool", ID: "b", Content: `"update result"`},
	}
	if len(messages) < len(want) || !slices.Equal(messages[len(messages)-len(want):], want) {
		t.Fatalf("continued messages = %s", raw)
	}
}

func TestWildcardApprovalRequiresOriginalModel(t *testing.T) {
	t.Parallel()
	host := &script{t: t, store: &approvalStore{}, replies: []string{
		`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"update","arguments":"{}"}}]}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`,
	}}
	prepare := func(model string) *Run {
		run := host.prepare(wire.Chat, strings.Replace(chatRequest, "demo", model, 1), nil)
		run.request.Named.Slug = "team/*"
		return run
	}
	first := prepare("team/model-a")
	if failure := first.Start(t.Context(), authority.Authority{}); failure != nil {
		t.Fatal(failure)
	}
	if out := first.Execute(t.Context()); out.Err != nil || out.Approval == nil || out.Approval.ContinuationToken != "token" {
		t.Fatalf("expected a paused workflow, got %+v", out)
	}
	approval := json.RawMessage(`{"approved":true,"continuation_token":"token","arguments":{"a":{}}}`)
	other := prepare("team/model-b")
	other.request.Approval = approval
	if err := other.prepareResume(t.Context()); err == nil || err.Code != "tool_approval_invalid" || other.resume != nil {
		t.Fatalf("approval accepted for a different model, error %v", err)
	}
	same := prepare("team/model-a")
	same.request.Approval = approval
	if err := same.prepareResume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if out := same.Execute(t.Context()); out.Err != nil || len(host.calls) != 1 || len(host.requests) != 2 || host.requests[1].Route != "team/model-a" {
		t.Fatalf("resume = %+v, tool calls = %d, turns = %d", out, len(host.calls), len(host.requests))
	}
}

func TestCallerControlsStayLocal(t *testing.T) {
	t.Parallel()
	route := (&script{}).CurrentRoute()
	for _, tc := range []struct{ fields, code string }{
		{`"olp_toolsets":["tools"],"olp_run_limits":{"max_duration_seconds":30}`, ""},
		{`"olp_toolsets":null`, "invalid_toolsets"},
		{`"olp_toolsets":["other"]`, "toolset_not_permitted"},
		{`"olp_toolsets":["tools","tools"]`, "toolset_not_permitted"},
		{`"olp_run_limits":{"max_iterations":0}`, "invalid_run_limits"},
	} {
		parsed, err := openai.Parse(wire.Chat, []byte("{"+tc.fields+","+chatRequest[1:]))
		if err != nil {
			t.Fatal(err)
		}
		controls, clean, failure := mcp.PrepareWorkflow(route, &limits.WorkflowBounds{MaxDurationSeconds: new(int64(12))}, parsed)
		if clean == nil || len(clean.Field("olp_toolsets"))+len(clean.Field("olp_run_limits")) != 0 || !bytes.Equal(clean.Field("messages"), parsed.Field("messages")) {
			t.Fatal(tc, failure)
		}
		if tc.code != "" {
			if failure == nil || failure.Code != tc.code {
				t.Fatal(tc, failure)
			}
			continue
		}
		if failure != nil ||
			controls.CapTimeout(time.Minute) != 12*time.Second ||
			controls.CapTimeout(time.Second) != time.Second {
			t.Fatal(tc, failure)
		}
	}
}

func TestToolLoopStopsBeforeExcessDispatch(t *testing.T) {
	t.Parallel()
	const reply = `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`
	for _, tc := range []struct {
		bounds, code string
		calls        int
	}{
		{`{"max_iterations":1}`, "tool_iteration_limit", 0},
		{`{"max_tool_calls":1}`, "tool_call_limit", 1},
		{`{"max_run_cost":"2"}`, "run_cost_unbounded", 0},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			host := &script{t: t, store: &approvalStore{}, replies: []string{reply, strings.Replace(reply, `"id":"a"`, `"id":"b"`, 1)}}
			run := host.prepare(wire.Chat, `{"olp_run_limits":`+tc.bounds+","+chatRequest[1:], nil)
			if e := run.Start(t.Context(), authority.Authority{}); e != nil {
				t.Fatal(e)
			}
			out := run.Execute(t.Context())
			if out.Err == nil || out.Err.Code != tc.code || len(host.calls) != tc.calls || len(host.requests) != tc.calls+1 {
				t.Fatalf("error %v calls %d turns %d", out.Err, len(host.calls), len(host.requests))
			}
		})
	}
}

func TestWorkflowUsageIsOmittedWhenATurnReportsNone(t *testing.T) {
	t.Parallel()
	const call = `[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{}"}}]`
	const usage = `{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}`
	unary := []string{
		`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":` + call + `}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"done"}}],"usage":` + usage + `}`,
	}
	streamed := []string{
		`data: {"id":"x","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":` + call + `},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n",
		`data: {"id":"y","choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}` + "\n\n" +
			`data: {"id":"y","choices":[],"usage":` + usage + `}` + "\n\ndata: [DONE]\n\n",
	}
	for _, tc := range []struct {
		name, request string
		replies       []string
	}{
		{"unary", chatRequest, unary},
		{"streaming", `{"stream":true,"stream_options":{"include_usage":true},` + chatRequest[1:], streamed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := &script{t: t, store: &approvalStore{}, replies: tc.replies}
			run := host.prepare(wire.Chat, tc.request, nil)
			if e := run.Start(t.Context(), authority.Authority{}); e != nil {
				t.Fatal(e)
			}
			out := run.Execute(t.Context())
			if out.Err != nil {
				t.Fatal(out.Err)
			}
			answer := string(run.FinalFrames)
			if tc.name == "unary" {
				answer = string(out.Completion.Body)
			}
			if !strings.Contains(answer, "done") || strings.Contains(answer, `"usage"`) {
				t.Fatalf("a partial total was reported: %s", answer)
			}
		})
	}
}

func TestCostCeilingIncludesEarlierTurns(t *testing.T) {
	t.Parallel()
	one, ok := rates.ParseCost("1")
	if !ok {
		t.Fatal("invalid price")
	}
	run := Run{priorCost: one, toolCost: one, bounds: limits.WorkflowBounds{MaxRunCost: new("4")}}
	if e := run.checkCost(one, one); e != nil {
		t.Fatal(e)
	}
	if e := run.checkCost(one, one.Add(one)); e == nil || e.Code != "run_cost_limit" {
		t.Fatal(e)
	}
	if e := run.ModelCostLimit(routing.Attempt{}, quota.Evidence{}, nil); e == nil || e.Code != "run_cost_unbounded" {
		t.Fatal(e)
	}
}

func TestPruningRequiresCompleteValidScores(t *testing.T) {
	t.Parallel()
	answers := func(second string) []byte {
		return fmt.Appendf(nil, `{"answers":{%q:{"type":"noul","noul":0.19},%q:{"type":"noul","noul":%s}}}`, protocols.WorkflowExchangeName(0), protocols.WorkflowExchangeName(1), second)
	}
	policy := guardrails.TypeSafePolicy{}
	selected, e := parsePruningSelection(answers("0.2"), 2, policy)
	if e != nil || !slices.Equal(selected, []int{0}) {
		t.Fatal(selected, e)
	}
	for _, raw := range [][]byte{answers("1.1"), answers("null"), []byte(`{"answers":{}}`)} {
		if got, e := parsePruningSelection(raw, 2, policy); e == nil || len(got) != 0 {
			t.Fatal(got, e)
		}
		open := policy
		open.Revision.OnError = guardrail.FailOpen
		if got, e := parsePruningSelection(raw, 2, open); e != nil || len(got) != 0 {
			t.Fatal(got, e)
		}
	}
}

func TestResponseMCPProjection(t *testing.T) {
	t.Parallel()
	tool := Tool{ToolsetID: "public", Definition: routing.MCPToolsetTool{Alias: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	items := responseMCPListings([]string{"public"}, []Tool{tool, {ToolsetID: "private"}})
	failed, err := responseMCPCall(tool, wire.ToolCall{Name: "lookup", Arguments: "{}"}, json.RawMessage(`{"isError":true,"content":["reason"]}`))
	if err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"id":"r","output":[{"type":"message","id":"answer"}]}`)
	projected, err := projectResponseMCPItems(original, append(items, failed), 4096)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		ID     string
		Output []responseMCPItem
	}
	if err := json.Unmarshal(projected, &response); err != nil {
		t.Fatal(err)
	}
	out := response.Output
	if response.ID != "r" ||
		len(out) != 3 ||
		out[0].Tools == nil ||
		len(*out[0].Tools) != 1 ||
		(*out[0].Tools)[0].Name != "lookup" ||
		out[1].Status != "failed" ||
		out[1].Error == nil ||
		string(out[1].Error.Content) != `["reason"]` ||
		out[1].Output != "" ||
		out[2].ID != "answer" {
		t.Fatal(string(projected))
	}
	if _, err := projectResponseMCPItems(original, items, int64(len(original))); err == nil {
		t.Fatal("oversized projection accepted")
	}
}
