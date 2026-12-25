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

func TestGeminiErrorInfoMetadata(t *testing.T) {
	t.Parallel()
	empty := ""
	model := "model"

	cases := []struct {
		name       string
		err        *Error
		wantStatus string
		wantField  string
		wantMeta   bool
	}{
		{
			name:       "nil param omits metadata",
			err:        AuthenticationError("invalid_api_key", "Provide a Gemini API key."),
			wantStatus: "UNAUTHENTICATED",
			wantMeta:   false,
		},
		{
			name:       "empty param omits metadata",
			err:        InvalidRequest("invalid_request", "Missing field.", &empty),
			wantStatus: "INVALID_ARGUMENT",
			wantMeta:   false,
		},
		{
			name:       "non-empty param encodes string map metadata",
			err:        InvalidRequest("capability_not_certified", "Choose a certified model.", &model),
			wantStatus: "INVALID_ARGUMENT",
			wantField:  "model",
			wantMeta:   true,
		},
	}

	assertGeminiBody := func(t *testing.T, body []byte, tc struct {
		name       string
		err        *Error
		wantStatus string
		wantField  string
		wantMeta   bool
	}) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error object, got %v", got)
		}
		if errObj["code"] != float64(tc.err.Status) {
			t.Fatalf("error.code = %v, want %d", errObj["code"], tc.err.Status)
		}
		if errObj["message"] != tc.err.Message {
			t.Fatalf("error.message = %v, want %q", errObj["message"], tc.err.Message)
		}
		if errObj["status"] != tc.wantStatus {
			t.Fatalf("error.status = %v, want %q", errObj["status"], tc.wantStatus)
		}
		details, ok := errObj["details"].([]any)
		if !ok || len(details) != 1 {
			t.Fatalf("error.details = %v, want 1 detail", errObj["details"])
		}
		detail, ok := details[0].(map[string]any)
		if !ok {
			t.Fatalf("details[0] = %T, want object", details[0])
		}
		if detail["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" {
			t.Fatalf("details[0].@type = %v, want google.rpc.ErrorInfo", detail["@type"])
		}
		if detail["reason"] != tc.err.Code {
			t.Fatalf("details[0].reason = %v, want %q", detail["reason"], tc.err.Code)
		}
		if detail["domain"] != "openllmproxy" {
			t.Fatalf("details[0].domain = %v, want openllmproxy", detail["domain"])
		}
		meta, hasMeta := detail["metadata"]
		if !tc.wantMeta {
			if hasMeta {
				t.Fatalf("details[0].metadata = %v, want omitted", meta)
			}
			return
		}
		if !hasMeta {
			t.Fatalf("details[0].metadata missing, want field=%q", tc.wantField)
		}
		metaMap, ok := meta.(map[string]any)
		if !ok {
			t.Fatalf("details[0].metadata = %T, want object", meta)
		}
		if len(metaMap) != 1 || metaMap["field"] != tc.wantField {
			t.Fatalf("details[0].metadata = %v, want map[field:%s]", metaMap, tc.wantField)
		}
	}

	for _, tc := range cases {
		t.Run("SurfaceBody/"+tc.name, func(t *testing.T) {
			t.Parallel()
			assertGeminiBody(t, tc.err.SurfaceBody("gemini"), tc)
		})
		t.Run("WriteSurfaceError/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			WriteSurfaceError(rec, tc.err, "gemini")
			if rec.Code != tc.err.Status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", ct)
			}
			assertGeminiBody(t, rec.Body.Bytes(), tc)
		})
	}
}
