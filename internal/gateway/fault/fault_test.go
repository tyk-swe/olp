package fault

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

func TestStagingErrorMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind       staging.Kind
		wantStatus int
		wantCode   string
	}{
		{staging.TooLarge, http.StatusRequestEntityTooLarge, "media_too_large"},
		{staging.Timeout, http.StatusRequestTimeout, "multipart_parser_timeout"},
		{staging.Overloaded, http.StatusServiceUnavailable, "media_admission_overloaded"},
		{staging.Unavailable, http.StatusServiceUnavailable, "media_spool_unavailable"},
		{staging.Invalid, http.StatusBadRequest, "invalid_request"},
	}
	for _, tc := range cases {
		got := StagingError(&staging.Error{Kind: tc.kind, Message: "detail"})
		if got.Status != tc.wantStatus || got.Code != tc.wantCode {
			t.Errorf("StagingError(%v) = (%d, %q), want (%d, %q)", tc.kind, got.Status, got.Code, tc.wantStatus, tc.wantCode)
		}
	}
}

func TestStreamWriterResponsesFlatErrorAndUnaryEnvelope(t *testing.T) {
	t.Parallel()
	param := "input"
	failure := &Error{
		Status:  http.StatusBadRequest,
		Type:    "invalid_request_error",
		Code:    "invalid_input",
		Message: "Input is invalid.",
		Param:   &param,
	}

	assertResponsesErrorEvent := func(t *testing.T, body string, wantSeq int) {
		t.Helper()
		if strings.Count(body, "event: error\n") != 1 {
			t.Fatalf("expected 1 error event, got body: %q", body)
		}
		_, data, found := strings.Cut(body, "event: error\ndata: ")
		if !found {
			t.Fatalf("missing event: error frame in %q", body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &got); err != nil {
			t.Fatalf("invalid JSON payload %q: %v", data, err)
		}
		if _, nested := got["error"]; nested {
			t.Fatalf("expected flat ResponseErrorEvent, got nested envelope: %v", got)
		}
		if got["type"] != "error" || got["code"] != "invalid_input" || got["message"] != "Input is invalid." || got["param"] != "input" {
			t.Fatalf("unexpected ResponseErrorEvent payload: %v", got)
		}
		seq, ok := got["sequence_number"].(float64)
		if !ok || seq != float64(wantSeq) {
			t.Fatalf("sequence_number = %v (%T), want %d", got["sequence_number"], got["sequence_number"], wantSeq)
		}
	}

	t.Run("committed wire.Responses emits flat ResponseErrorEvent", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		if err := sw.Emit([]byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		assertResponsesErrorEvent(t, rec.Body.String(), 1)
	})

	t.Run("committed wire.Responses tracks explicit sequence_number", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		if err := sw.Emit([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0}\n\n")); err != nil {
			t.Fatal(err)
		}
		if err := sw.Emit([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":4}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		assertResponsesErrorEvent(t, rec.Body.String(), 5)
	})

	t.Run("committed wire.Responses scans multi-event frames", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		multi := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0}\n\n" +
			"event: response.in_progress\ndata: {\"type\":\"response.in_progress\",\"sequence_number\":2}\n\n" +
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n"
		if err := sw.Emit([]byte(multi)); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		assertResponsesErrorEvent(t, rec.Body.String(), 4)
	})

	t.Run("pre-committed wire.Responses without prior Emit uses sequence_number 0", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses, Committed: true}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		assertResponsesErrorEvent(t, rec.Body.String(), 0)
	})

	t.Run("direct StreamBody(wire.Responses) emits sequence_number 0", func(t *testing.T) {
		t.Parallel()
		var got map[string]any
		if err := json.Unmarshal(failure.StreamBody(wire.Responses), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		seq, ok := got["sequence_number"].(float64)
		if !ok || seq != 0 {
			t.Fatalf("sequence_number = %v (%T), want 0", got["sequence_number"], got["sequence_number"])
		}
	})

	t.Run("committed wire.Responses after response.failed omits duplicate event: error", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		if err := sw.Emit([]byte("event: response.failed\ndata: {\"type\":\"response.failed\"}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected duplicate event: error after response.failed: %q", rec.Body.String())
		}
	})

	t.Run("unary WriteSurfaceError keeps nested OpenAI envelope", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		WriteSurfaceError(rec, failure, "openai")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		nested, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected nested error object, got %v", got)
		}
		if nested["type"] != "invalid_request_error" || nested["code"] != "invalid_input" || nested["message"] != "Input is invalid." || nested["param"] != "input" {
			t.Fatalf("unexpected nested error body: %v", nested)
		}
	})

	t.Run("committed wire.Chat keeps nested OpenAI envelope", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Chat}
		if err := sw.Emit([]byte("data: {\"id\":\"chatcmpl-1\"}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		body := rec.Body.String()
		if strings.Contains(body, "event: error\n") {
			t.Fatalf("chat stream should not emit event: error header: %q", body)
		}
		_, data, found := strings.CutLast(body, "data: ")
		if !found {
			t.Fatalf("missing chat stream data: %q", body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if _, ok := got["error"].(map[string]any); !ok {
			t.Fatalf("chat stream should keep nested error envelope, got %v", got)
		}
	})
}
