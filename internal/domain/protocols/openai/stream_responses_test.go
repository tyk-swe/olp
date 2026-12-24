package openai

import (
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestResponsesStreamErrorEventParsing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		payload   string
		wantCode  string
		wantMsg   string
		wantParam string
	}{
		{
			name:      "flat ResponseErrorEvent",
			payload:   `{"type":"error","code":"rate_limit_exceeded","message":"Rate limit reached","param":"input","sequence_number":2}`,
			wantCode:  "rate_limit_exceeded",
			wantMsg:   "Rate limit reached",
			wantParam: "input",
		},
		{
			name:      "flat with null code and param",
			payload:   `{"type":"error","code":null,"message":"Internal failure","param":null}`,
			wantCode:  "",
			wantMsg:   "Internal failure",
			wantParam: "",
		},
		{
			name:      "flat with numeric code",
			payload:   `{"type":"error","code":429,"message":"Too many requests"}`,
			wantCode:  "429",
			wantMsg:   "Too many requests",
			wantParam: "",
		},
		{
			name:      "nested error object fallback",
			payload:   `{"type":"error","error":{"type":"invalid_request_error","code":"bad_param","message":"Invalid input","param":"tools"}}`,
			wantCode:  "bad_param",
			wantMsg:   "Invalid input",
			wantParam: "tools",
		},
		{
			name:      "empty error event falls back to generic message",
			payload:   `{"type":"error"}`,
			wantCode:  "",
			wantMsg:   "upstream reported an error",
			wantParam: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			input := "event: error\ndata: " + tc.payload + "\n\n"
			var emitted [][]byte
			_, err := StreamMetadataEvents(wire.Responses, wire.Responses, strings.NewReader(input), 4096, "route", true, func(frame []byte) error {
				emitted = append(emitted, append([]byte(nil), frame...))
				return nil
			}, nil)
			if len(emitted) != 0 {
				t.Fatalf("emitted %d frames for event: error, want 0: %q", len(emitted), emitted)
			}
			upstream, ok := errors.AsType[*wire.UpstreamError](err)
			if !ok {
				t.Fatalf("err = %T (%v), want *wire.UpstreamError", err, err)
			}
			if upstream.Code != tc.wantCode || upstream.Message != tc.wantMsg || upstream.Param != tc.wantParam {
				t.Fatalf("UpstreamError = %+v, want code=%q message=%q param=%q", upstream, tc.wantCode, tc.wantMsg, tc.wantParam)
			}
		})
	}
}

func TestResponsesStreamPreservesResponseFailedLifecycle(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","object":"response","model":"upstream-model","status":"in_progress","output":[]}}`,
		``,
		`event: response.failed`,
		`data: {"type":"response.failed","response":{"id":"resp_1","object":"response","model":"upstream-model","status":"failed","output":[],"error":{"code":"server_error","message":"generation failed"}}}`,
		``,
		``,
	}, "\n")
	var emitted []string
	completion, err := StreamMetadataEvents(wire.Responses, wire.Responses, strings.NewReader(input), 4096, "team-route", true, func(frame []byte) error {
		emitted = append(emitted, string(frame))
		return nil
	}, nil)
	if len(emitted) != 2 {
		t.Fatalf("emitted %d frames, want 2: %q", len(emitted), emitted)
	}
	if !strings.HasPrefix(emitted[1], "event: response.failed\n") || !strings.Contains(emitted[1], `"model":"team-route"`) {
		t.Fatalf("unexpected second frame: %q", emitted[1])
	}
	if completion == nil || !completion.Terminal || completion.Failure == nil {
		t.Fatalf("completion = %+v, want terminal failure", completion)
	}
	upstream, ok := errors.AsType[*wire.UpstreamError](err)
	if !ok || upstream.Code != "server_error" || upstream.Message != "generation failed" {
		t.Fatalf("err = %v, want server_error / generation failed", err)
	}
}
