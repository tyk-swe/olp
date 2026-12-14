package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

const created = 1700000000
const chatRequest = `{"model":"demo","messages":[{"role":"user","content":"update"}]}`
const streamRequest = `{"model":"demo","input":"lookup","stream":true}`

type script struct {
	Host
	ToolRunner
	t        *testing.T
	replies  []string
	requests []*wire.Request
	calls    []mcp.WorkflowCall
	store    RunStore
}

func (s *script) prepare(family wire.Format, body string, approval json.RawMessage) *Run {
	s.t.Helper()
	parsed, err := openai.Parse(family, []byte(body))
	if err != nil {
		s.t.Fatal(err)
	}
	route := s.CurrentRoute()
	controls, clean, failure := ParseControls(route, nil, parsed)
	if failure != nil {
		s.t.Fatal(failure)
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
func (*script) Evidence() quota.Evidence  { return quota.Evidence{} }
func (*script) TightenDeadline(time.Time) {}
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

func (*script) Resolve(context.Context, authority.Authority, *release.Release, []string) ([]Tool, error) {
	return []Tool{
		{ToolsetID: "tools", Definition: routing.MCPToolsetTool{Alias: "lookup", Classification: "read_only"}},
		{ToolsetID: "tools", Definition: routing.MCPToolsetTool{Alias: "update", Classification: "write"}},
	}, nil
}

func (s *script) Call(_ context.Context, call mcp.WorkflowCall) (json.RawMessage, error) {
	s.calls = append(s.calls, call)
	return json.Marshal(call.Tool.Definition.Alias + " result")
}

func TestWorkflowPauseEventsUseInjectedClock(t *testing.T) {
	t.Parallel()
	for family, request := range map[wire.Format]string{wire.Chat: chatRequest, wire.Responses: streamRequest} {
		host := &script{t: t}
		run := host.prepare(family, request, nil)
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
			Response Pause
		}
		if err := json.Unmarshal([]byte(frame.Data), &event); err != nil {
			t.Fatal(err)
		}
		if family == wire.Chat && event.Created != created || family == wire.Responses && event.Response.CreatedAt != created {
			t.Fatalf("%s pause should use timestamp %d, got %s", family, created, frames)
		}
	}
}

func TestCancelledStreamEndsWithoutAnotherToolTurn(t *testing.T) {
	t.Parallel()
	const frames = `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"lookup","arguments":"{}","call_id":"c","status":"completed"}}

data: {"type":"response.cancelled","response":{"id":"r","status":"cancelled","output":[]}}

`
	host := &script{t: t, replies: []string{frames}}
	run := host.prepare(wire.Responses, streamRequest, nil)
	out := run.Execute(t.Context())
	if out.Err != nil || len(host.calls) != 0 || !bytes.Contains(run.FinalFrames, []byte("response.cancelled")) {
		t.Fatalf("cancelled turn ended with %v, %d calls and frames %s", out.Err, len(host.calls), run.FinalFrames)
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
