package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestWorkflowPauseEventsUseInjectedClock(t *testing.T) {
	t.Parallel()
	fixed := time.Unix(1700000000, 0).UTC()
	pause := &Pause{Type: "tool_approval_required", ContinuationToken: "tok"}

	chatEvents, err := pauseEvents(wire.Chat, "route", "id1", pause, fixed)
	if err != nil || len(chatEvents) == 0 {
		t.Fatalf("chat pauseEvents = %+v, %v", chatEvents, err)
	}
	var chat pauseChatEvent
	if err := json.Unmarshal(chatEvents[0].data, &chat); err != nil {
		t.Fatal(err)
	}
	if chat.Created != fixed.Unix() {
		t.Fatalf("chat Created = %d, want %d", chat.Created, fixed.Unix())
	}

	respEvents, err := pauseEvents(wire.Responses, "route", "id2", pause, fixed)
	if err != nil || len(respEvents) == 0 {
		t.Fatalf("responses pauseEvents = %+v, %v", respEvents, err)
	}
	var resp pauseResponseEvent
	if err := json.Unmarshal(respEvents[0].data, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Response.CreatedAt != fixed.Unix() {
		t.Fatalf("responses CreatedAt = %d, want %d", resp.Response.CreatedAt, fixed.Unix())
	}
}

type cancelledTurn struct {
	Host
	t *testing.T
}

func (cancelledTurn) CurrentRoute() *routing.Route { return &routing.Route{Slug: "demo"} }

func (cancelledTurn) CheckAuthority(context.Context, *routing.Route, string) (*authority.Authority, *fault.Error) {
	return &authority.Authority{}, nil
}

func (h cancelledTurn) RunModel(_ context.Context, _ *wire.Request, _ authority.Authority, emit func([]byte) error) Outcome {
	const frames = `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","name":"lookup","arguments":"{}","call_id":"c","status":"completed"}}

data: {"type":"response.cancelled","response":{"id":"r","status":"cancelled","output":[]}}

`
	completion, err := openai.StreamMetadataEvents(wire.Responses, wire.Responses, strings.NewReader(frames), 8192, "demo", true, emit, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	return Outcome{Completion: completion}
}

func TestCancelledStreamEndsWithoutAnotherToolTurn(t *testing.T) {
	t.Parallel()
	host := cancelledTurn{t: t}
	engine := Engine{MaxEventBytes: 8192, MaxResponseBytes: 8192}
	req := Request{
		Family: wire.Responses, Parsed: &wire.Request{Family: wire.Responses, Stream: true},
		Named: host.CurrentRoute(), State: &State{}, RunLimits: limits.WorkflowBounds{MaxIterations: new(int64(1))},
	}
	out := engine.Execute(t.Context(), host, &req)
	if out.Err != nil || !bytes.Contains(req.State.FinalFrames, []byte("response.cancelled")) {
		t.Fatalf("cancelled turn ended with %v and frames %s", out.Err, req.State.FinalFrames)
	}
}
