package realtime_test

import (
	"testing"

	"github.com/coder/websocket"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/surface/realtime"
)

const create = `{"type":"response.create"}`

func done(id, usage string) string {
	return `{"type":"response.done","response":{"id":"` + id + `","usage":` + usage + `}}`
}

func created(id string) string {
	return `{"type":"response.created","response":{"id":"` + id + `"}}`
}

func provider(tracker *realtime.Tracker, strict bool, frames ...string) *wire.Usage {
	var last *wire.Usage
	for _, frame := range frames {
		last = tracker.ProviderFrame(websocket.MessageText, []byte(frame), strict)
	}
	return last
}

func client(tracker *realtime.Tracker, frames ...string) {
	for _, frame := range frames {
		tracker.ClientFrame(websocket.MessageText, []byte(frame))
	}
}

func TestConcurrentResponsesFinishIndependently(t *testing.T) {
	usage := `{"input_tokens":1,"output_tokens":1}`
	var tracker realtime.Tracker
	client(&tracker, create, create)
	provider(&tracker, true, created("resp_a"), created("resp_b"), done("resp_a", usage))
	if !tracker.Pending() {
		t.Fatal("the second response is no longer owed after the first finished")
	}
	provider(&tracker, true, done("resp_b", usage))
	if tracker.Pending() {
		t.Fatal("both responses finished and one is still owed")
	}
}

func TestResponseDoneCancelledOrFailedAllowsMissingUsage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		frame string
	}{
		{
			name:  "cancelled without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"cancelled"}}`,
		},
		{
			name:  "cancelled with null usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"cancelled","usage":null}}`,
		},
		{
			name:  "failed without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"failed"}}`,
		},
		{
			name:  "failed with null usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"failed","usage":null}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, create)
			u := provider(&tracker, true, created("resp_1"), tc.frame)
			if u != nil {
				t.Fatalf("usage = %+v, want nil", u)
			}
			if tracker.Pending() {
				t.Fatalf("tracker.Pending() = true after %s, want false", tc.name)
			}
		})
	}
}

func TestResponseDoneCancelledOrFailedWithUsageValidatesAndReturnsUsage(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"cancelled", "failed"} {
		t.Run(status+" valid usage", func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, create)
			frame := `{"type":"response.done","response":{"id":"resp_1","status":"` + status + `","usage":{"input_tokens":12,"output_tokens":3}}}`
			u := provider(&tracker, true, created("resp_1"), frame)
			if u == nil {
				t.Fatal("usage = nil, want non-nil")
			}
			if u.InputTokens != 12 || u.OutputTokens != 3 {
				t.Fatalf("usage = (%d, %d), want (12, 3)", u.InputTokens, u.OutputTokens)
			}
			if tracker.Pending() {
				t.Fatal("tracker.Pending() = true, want false")
			}
		})

		t.Run(status+" invalid usage", func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, create)
			frame := `{"type":"response.done","response":{"id":"resp_1","status":"` + status + `","usage":{"input_tokens":12}}}`
			u := provider(&tracker, true, created("resp_1"), frame)
			if u != nil {
				t.Fatalf("usage = %+v, want nil", u)
			}
			if !tracker.Pending() {
				t.Fatal("tracker.Pending() = false for invalid usage, want true")
			}
		})
	}
}

func TestResponseDoneRequiresUsageForOtherStatusesOrInvalidResponse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		frame string
	}{
		{
			name:  "completed without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"completed"}}`,
		},
		{
			name:  "completed with null usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"completed","usage":null}}`,
		},
		{
			name:  "incomplete without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"incomplete"}}`,
		},
		{
			name:  "omitted status without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1"}}`,
		},
		{
			name:  "null status without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":null}}`,
		},
		{
			name:  "unrecognized status without usage",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":"in_progress"}}`,
		},
		{
			name:  "non-string status",
			frame: `{"type":"response.done","response":{"id":"resp_1","status":123,"usage":{"input_tokens":1,"output_tokens":1}}}`,
		},
		{
			name:  "missing response object",
			frame: `{"type":"response.done","response_id":"resp_1"}`,
		},
		{
			name:  "null response object",
			frame: `{"type":"response.done","response_id":"resp_1","response":null}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, create)
			u := provider(&tracker, true, created("resp_1"), tc.frame)
			if u != nil {
				t.Fatalf("usage = %+v, want nil", u)
			}
			if !tracker.Pending() {
				t.Fatalf("tracker.Pending() = false for %s, want true", tc.name)
			}
		})
	}
}
