package realtime_test

import (
	"strings"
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

func createWithEventID(id string) string {
	return `{"type":"response.create","event_id":"` + id + `"}`
}

func TestProviderErrorClearsMatchingNamedResponseCreate(t *testing.T) {
	t.Parallel()
	var tracker realtime.Tracker
	client(&tracker, createWithEventID("evt_1"))
	if !tracker.Pending() {
		t.Fatal("tracker.Pending() = false after response.create, want true")
	}
	u := provider(&tracker, true, `{"type":"error","error":{"code":"conversation_already_has_active_response","event_id":"evt_1"}}`)
	if u != nil {
		t.Fatalf("usage = %+v, want nil", u)
	}
	if tracker.Pending() {
		t.Fatal("tracker.Pending() = true after matching error event, want false")
	}
}

func TestProviderErrorWithoutEventIDClearsUnnamedResponseCreate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		frame string
	}{
		{
			name:  "error object without event_id",
			frame: `{"type":"error","error":{"code":"invalid_request_error"}}`,
		},
		{
			name:  "error object with null event_id",
			frame: `{"type":"error","error":{"code":"invalid_request_error","event_id":null}}`,
		},
		{
			name:  "error object with empty event_id",
			frame: `{"type":"error","error":{"code":"invalid_request_error","event_id":""}}`,
		},
		{
			name:  "missing error object",
			frame: `{"type":"error"}`,
		},
		{
			name:  "null error object",
			frame: `{"type":"error","error":null}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, create)
			u := provider(&tracker, true, tc.frame)
			if u != nil {
				t.Fatalf("usage = %+v, want nil", u)
			}
			if tracker.Pending() {
				t.Fatalf("tracker.Pending() = true after %s, want false", tc.name)
			}
		})
	}

	t.Run("unnamed error clears only unnamed entry and preserves named entry", func(t *testing.T) {
		t.Parallel()
		var tracker realtime.Tracker
		client(&tracker, createWithEventID("evt_named"), create)
		provider(&tracker, true, `{"type":"error","error":{"code":"invalid_request_error"}}`)
		if !tracker.Pending() {
			t.Fatal("tracker.Pending() = false while named request is still pending, want true")
		}
		// A second unnamed error must not clear the named request.
		provider(&tracker, true, `{"type":"error","error":{"code":"invalid_request_error"}}`)
		if !tracker.Pending() {
			t.Fatal("tracker.Pending() = false after unnamed error against named request, want true")
		}
		provider(&tracker, true, `{"type":"error","error":{"code":"invalid_request_error","event_id":"evt_named"}}`)
		if tracker.Pending() {
			t.Fatal("tracker.Pending() = true after matching named error, want false")
		}
	})
}

func TestProviderErrorWithUnrelatedEventIDPreservesPending(t *testing.T) {
	t.Parallel()
	t.Run("named pending request", func(t *testing.T) {
		t.Parallel()
		var tracker realtime.Tracker
		client(&tracker, createWithEventID("evt_create"))
		provider(&tracker, true, `{"type":"error","error":{"code":"invalid_request_error","event_id":"evt_session_update"}}`)
		if !tracker.Pending() {
			t.Fatal("tracker.Pending() = false after unrelated error event_id, want true")
		}
	})

	t.Run("unnamed pending request", func(t *testing.T) {
		t.Parallel()
		var tracker realtime.Tracker
		client(&tracker, create)
		provider(&tracker, true, `{"type":"error","error":{"code":"invalid_request_error","event_id":"evt_session_update"}}`)
		if !tracker.Pending() {
			t.Fatal("tracker.Pending() = false after unrelated error event_id, want true")
		}
	})
}

func TestProviderErrorDuringConcurrentTurnsPreservesActiveResponse(t *testing.T) {
	t.Parallel()
	usage := `{"input_tokens":4,"output_tokens":2}`
	var tracker realtime.Tracker
	client(&tracker, createWithEventID("evt_1"), createWithEventID("evt_2"))
	provider(&tracker, true,
		created("resp_1"),
		`{"type":"error","error":{"code":"conversation_already_has_active_response","event_id":"evt_2"}}`,
	)
	if !tracker.Pending() {
		t.Fatal("tracker.Pending() = false while resp_1 is still active, want true")
	}
	// Additional error frames do not clear active responses.
	provider(&tracker, true, `{"type":"error","error":{"code":"server_error"}}`)
	if !tracker.Pending() {
		t.Fatal("tracker.Pending() = false while resp_1 is still active after error, want true")
	}
	u := provider(&tracker, true, done("resp_1", usage))
	if u == nil || u.InputTokens != 4 || u.OutputTokens != 2 {
		t.Fatalf("usage = %+v, want (4, 2)", u)
	}
	if tracker.Pending() {
		t.Fatal("tracker.Pending() = true after active response finished and rejected turn cleared, want false")
	}
}

func TestProviderMalformedErrorFrameMarksTrackerUnknown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		frame string
	}{
		{
			name:  "non-object error",
			frame: `{"type":"error","error":"boom"}`,
		},
		{
			name:  "non-string error code",
			frame: `{"type":"error","error":{"code":123,"event_id":"evt_1"}}`,
		},
		{
			name:  "non-string error event_id",
			frame: `{"type":"error","error":{"code":"bad","event_id":123}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, createWithEventID("evt_1"))
			provider(&tracker, true, tc.frame)
			if !tracker.Pending() {
				t.Fatalf("tracker.Pending() = false for %s, want true", tc.name)
			}
			// Even a subsequent valid matching error cannot clear unknown state.
			provider(&tracker, true, `{"type":"error","error":{"code":"bad","event_id":"evt_1"}}`)
			if !tracker.Pending() {
				t.Fatalf("tracker.Pending() = false after unknown state for %s, want true", tc.name)
			}
		})
	}
}

func TestClientResponseCreateInvalidOrOversizedEventIDMarksUnknown(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		frame string
	}{
		{
			name:  "non-string event_id",
			frame: `{"type":"response.create","event_id":123}`,
		},
		{
			name:  "oversized event_id",
			frame: `{"type":"response.create","event_id":"` + strings.Repeat("a", 513) + `"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tracker realtime.Tracker
			client(&tracker, tc.frame)
			if !tracker.Pending() {
				t.Fatalf("tracker.Pending() = false for %s, want true", tc.name)
			}
			provider(&tracker, true, created("resp_1"), done("resp_1", `{"input_tokens":1,"output_tokens":1}`))
			if !tracker.Pending() {
				t.Fatalf("tracker.Pending() = false after done with unknown state for %s, want true", tc.name)
			}
		})
	}
}
