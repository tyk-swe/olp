package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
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
