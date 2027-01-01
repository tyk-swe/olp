package fault

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/limits"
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

	t.Run("committed wire.Responses after event: error omits duplicate event: error", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		if err := sw.Emit([]byte("event: error\ndata: {\"type\":\"error\",\"code\":\"upstream_error\",\"message\":\"boom\",\"sequence_number\":1}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Count(rec.Body.String(), "event: error\n") != 1 {
			t.Fatalf("unexpected duplicate event: error after event: error: %q", rec.Body.String())
		}
	})

	for _, terminalEvent := range []string{"response.completed", "response.incomplete", "response.cancelled"} {
		t.Run("committed wire.Responses after "+terminalEvent+" by SSE event name omits event: error", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: wire.Responses}
			frame := "event: " + terminalEvent + "\ndata: {\"sequence_number\":2}\n\n"
			if err := sw.Emit([]byte(frame)); err != nil {
				t.Fatal(err)
			}
			if status := sw.Finish(failure, false); status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if strings.Contains(rec.Body.String(), "event: error\n") {
				t.Fatalf("unexpected event: error after %s SSE event: %q", terminalEvent, rec.Body.String())
			}
		})

		t.Run("committed wire.Responses after "+terminalEvent+" by JSON type omits event: error", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: wire.Responses}
			frame := "data: {\"type\":\"" + terminalEvent + "\",\"sequence_number\":3}\n\n"
			if err := sw.Emit([]byte(frame)); err != nil {
				t.Fatal(err)
			}
			if status := sw.Finish(failure, false); status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if strings.Contains(rec.Body.String(), "event: error\n") {
				t.Fatalf("unexpected event: error after %s JSON type: %q", terminalEvent, rec.Body.String())
			}
		})

		t.Run("committed wire.Responses after multi-event frame ending in "+terminalEvent+" omits event: error", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: wire.Responses}
			multi := "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0}\n\n" +
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1}\n\n" +
				"event: " + terminalEvent + "\ndata: {\"type\":\"" + terminalEvent + "\",\"sequence_number\":2}\n\n"
			if err := sw.Emit([]byte(multi)); err != nil {
				t.Fatal(err)
			}
			if status := sw.Finish(failure, false); status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if strings.Contains(rec.Body.String(), "event: error\n") {
				t.Fatalf("unexpected event: error after multi-event %s frame: %q", terminalEvent, rec.Body.String())
			}
		})
	}

	for _, nonTerminalEvent := range []string{"response.created", "response.queued", "response.in_progress", "response.output_text.delta"} {
		t.Run("committed wire.Responses after non-terminal "+nonTerminalEvent+" still emits event: error", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: wire.Responses}
			frame := "event: " + nonTerminalEvent + "\ndata: {\"type\":\"" + nonTerminalEvent + "\",\"sequence_number\":2}\n\n"
			if err := sw.Emit([]byte(frame)); err != nil {
				t.Fatal(err)
			}
			if status := sw.Finish(failure, false); status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			assertResponsesErrorEvent(t, rec.Body.String(), 3)
		})
	}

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

func TestBedrockUnaryErrorTypeMapping(t *testing.T) {
	t.Parallel()
	param := "modelId"
	cases := []struct {
		name     string
		err      *Error
		wantType string
	}{
		{
			name:     "400 invalid_request",
			err:      InvalidRequest("invalid_request", "Bad request.", &param),
			wantType: "ValidationException",
		},
		{
			name:     "400 content_filter",
			err:      InvalidRequest("content_filter", "Blocked by content filter.", nil),
			wantType: "ValidationException",
		},
		{
			name:     "422 policy_conflict",
			err:      PolicyUnavailable("policy_conflict", "Policy conflict."),
			wantType: "ValidationException",
		},
		{
			name:     "401 authentication error",
			err:      AuthenticationError("invalid_api_key", "Missing or invalid API key."),
			wantType: "AccessDeniedException",
		},
		{
			name:     "403 permission error",
			err:      PermissionError("route_forbidden", "Route not allowed."),
			wantType: "AccessDeniedException",
		},
		{
			name:     "403 unknown permission code falls back by status",
			err:      PermissionError("custom_denied_code", "Denied."),
			wantType: "AccessDeniedException",
		},
		{
			name:     "404 route_not_found",
			err:      ModelNotFound("missing-model"),
			wantType: "ResourceNotFoundException",
		},
		{
			name:     "404 not_found",
			err:      NotFoundError("not_found", "Unknown endpoint."),
			wantType: "ResourceNotFoundException",
		},
		{
			name:     "429 rate_limit_exceeded",
			err:      &Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "Limit exceeded."},
			wantType: "ThrottlingException",
		},
		{
			name:     "429 upstream_rate_limit",
			err:      &Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "upstream_rate_limit", Message: "Upstream throttled."},
			wantType: "ThrottlingException",
		},
		{
			name:     "503 request_admission_overloaded",
			err:      Overloaded,
			wantType: "ServiceUnavailableException",
		},
		{
			name:     "503 supply_budget_exhausted",
			err:      ServerError(http.StatusServiceUnavailable, "supply_budget_exhausted", "Budget exhausted."),
			wantType: "ServiceUnavailableException",
		},
		{
			name:     "502 upstream_unavailable",
			err:      ServerError(http.StatusBadGateway, "upstream_unavailable", "Upstream unreachable."),
			wantType: "ServiceUnavailableException",
		},
		{
			name:     "504 gateway_timeout",
			err:      ServerError(http.StatusGatewayTimeout, "gateway_timeout", "Upstream timed out."),
			wantType: "ModelTimeoutException",
		},
		{
			name:     "500 internal_error",
			err:      ServerError(http.StatusInternalServerError, "internal_error", "Internal failure."),
			wantType: "InternalServerException",
		},
		{
			name:     "502 provider_protocol_error",
			err:      ServerError(http.StatusBadGateway, "provider_protocol_error", "Malformed upstream response."),
			wantType: "InternalServerException",
		},
		{
			name:     "passthrough ValidationException preserved",
			err:      &Error{Status: http.StatusBadRequest, Code: "ValidationException", Message: "Malformed input."},
			wantType: "ValidationException",
		},
		{
			name:     "passthrough ThrottlingException preserved",
			err:      &Error{Status: http.StatusTooManyRequests, Code: "ThrottlingException", Message: "Rate exceeded."},
			wantType: "ThrottlingException",
		},
		{
			name:     "passthrough custom PascalCase exception preserved",
			err:      &Error{Status: http.StatusBadRequest, Code: "ModelErrorException", Message: "Model failed."},
			wantType: "ModelErrorException",
		},
		{
			name:     "passthrough short PascalCase exception preserved",
			err:      &Error{Status: http.StatusBadRequest, Code: "Invalid", Message: "Invalid."},
			wantType: "Invalid",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			WriteSurfaceError(rec, tc.err, "bedrock")
			if rec.Code != tc.err.Status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", ct)
			}
			if got := rec.Header().Get("X-Amzn-Errortype"); got != tc.wantType {
				t.Fatalf("X-Amzn-Errortype = %q, want %q", got, tc.wantType)
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("invalid JSON body: %v", err)
			}
			if body["message"] != tc.err.Message {
				t.Fatalf("body.message = %v, want %q", body["message"], tc.err.Message)
			}
			if body["code"] != tc.err.Code {
				t.Fatalf("body.code = %v, want %q", body["code"], tc.err.Code)
			}
		})
	}
}

func TestBedrockErrorDocsInSync(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../docs/use/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	guide := string(raw)
	checkMapping := func(input, exception string) {
		t.Helper()
		for line := range strings.Lines(guide) {
			if strings.Contains(line, "`"+input+"`") && strings.Contains(line, "`"+exception+"`") {
				return
			}
		}
		t.Errorf("docs/use/compatibility.md is missing the Bedrock mapping from %q to %q", input, exception)
	}

	// Unary errors map the gateway code. These committed stream failures
	// fall back to the status, which can yield a different exception.
	for _, failure := range []*Error{
		InvalidRequest("invalid_value", "Invalid model.", nil),
		ServerError(http.StatusBadGateway, "upstream_unavailable", "Upstream unavailable."),
		ServerError(http.StatusGatewayTimeout, "gateway_timeout", "Gateway timed out."),
	} {
		checkMapping(failure.Code, bedrockErrorType(failure))
		checkMapping(strconv.Itoa(failure.Status), bedrockStreamExceptionType(failure))
	}
}

func TestBedrockStreamWriterExceptionHeaders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name              string
		failure           *Error
		wantExceptionType string
	}{
		{
			name:              "429 throttling",
			failure:           &Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "Too many requests."},
			wantExceptionType: "throttlingException",
		},
		{
			name:              "400 validation",
			failure:           InvalidRequest("invalid_request", "Invalid request.", nil),
			wantExceptionType: "validationException",
		},
		{
			name:              "422 policy validation",
			failure:           PolicyUnavailable("policy_conflict", "Guardrail conflict."),
			wantExceptionType: "validationException",
		},
		{
			name:              "503 service unavailable",
			failure:           ServerError(http.StatusServiceUnavailable, "supply_budget_exhausted", "Budget exhausted."),
			wantExceptionType: "serviceUnavailableException",
		},
		{
			name:              "500 internal server error",
			failure:           ServerError(http.StatusInternalServerError, "internal_error", "Internal error."),
			wantExceptionType: "internalServerException",
		},
		{
			name:              "502 bad gateway",
			failure:           ServerError(http.StatusBadGateway, "upstream_unavailable", "Upstream down."),
			wantExceptionType: "internalServerException",
		},
		{
			name:              "504 gateway timeout",
			failure:           ServerError(http.StatusGatewayTimeout, "gateway_timeout", "Timed out."),
			wantExceptionType: "internalServerException",
		},
		{
			name:              "explicit modelStreamErrorException",
			failure:           ServerError(http.StatusBadGateway, "modelStreamErrorException", "Model stream failed."),
			wantExceptionType: "modelStreamErrorException",
		},
		{
			name:              "explicit model_stream_error",
			failure:           ServerError(http.StatusBadGateway, "model_stream_error", "Model stream failed."),
			wantExceptionType: "modelStreamErrorException",
		},
		{
			name:              "unclassified model stream status",
			failure:           &Error{Status: http.StatusFailedDependency, Code: "model_failed", Message: "Model failed mid-stream."},
			wantExceptionType: "modelStreamErrorException",
		},
		{
			name:              "passthrough camelCase throttlingException",
			failure:           ServerError(http.StatusBadGateway, "throttlingException", "Upstream throttled mid-stream."),
			wantExceptionType: "throttlingException",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: wire.Bedrock, Committed: true}
			if status := sw.Finish(tc.failure, false); status != http.StatusOK {
				t.Fatalf("Finish status = %d, want 200", status)
			}
			msg, err := eventstream.NewDecoder().Decode(bytes.NewReader(rec.Body.Bytes()), nil)
			if err != nil {
				t.Fatalf("decode EventStream message: %v", err)
			}
			assertHeader := func(name, want string) {
				t.Helper()
				val := msg.Headers.Get(name)
				if val == nil {
					t.Fatalf("missing EventStream header %q (headers=%v)", name, msg.Headers)
				}
				if got := val.String(); got != want {
					t.Fatalf("EventStream header %q = %q, want %q", name, got, want)
				}
			}
			assertHeader(":message-type", "exception")
			assertHeader(":content-type", "application/json")
			assertHeader(":exception-type", tc.wantExceptionType)

			var payload map[string]string
			if err := json.Unmarshal(msg.Payload, &payload); err != nil {
				t.Fatalf("invalid EventStream JSON payload: %v", err)
			}
			if payload["message"] != tc.failure.Message || payload["code"] != tc.failure.Code {
				t.Fatalf("payload = %v, want message=%q code=%q", payload, tc.failure.Message, tc.failure.Code)
			}
		})
	}

	t.Run("uncommitted bedrock stream delegates to WriteSurfaceError with canonical header", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Bedrock}
		failure := &Error{Status: http.StatusTooManyRequests, Type: "rate_limit_error", Code: "rate_limit_exceeded", Message: "Limit exceeded."}
		if status := sw.Finish(failure, false); status != http.StatusTooManyRequests {
			t.Fatalf("Finish status = %d, want 429", status)
		}
		if got := rec.Header().Get("X-Amzn-Errortype"); got != "ThrottlingException" {
			t.Fatalf("X-Amzn-Errortype = %q, want ThrottlingException", got)
		}
	})

	t.Run("wire.BedrockInvoke uncommitted delegates to WriteSurfaceError", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.BedrockInvoke}
		failure := ServerError(http.StatusBadGateway, "upstream_error", "Stream ended early.")
		if status := sw.Finish(failure, false); status != http.StatusBadGateway {
			t.Fatalf("Finish status = %d, want 502", status)
		}
		if got := rec.Header().Get("X-Amzn-Errortype"); got != "InternalServerException" {
			t.Fatalf("X-Amzn-Errortype = %q, want InternalServerException", got)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", got)
		}
	})

	t.Run("wire.BedrockInvoke committed emits EventStream exception and default Content-Type", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.BedrockInvoke}
		if err := sw.Emit([]byte("frame")); err != nil {
			t.Fatal(err)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/vnd.amazon.eventstream" {
			t.Fatalf("Content-Type = %q, want application/vnd.amazon.eventstream", got)
		}
		failure := ServerError(http.StatusBadGateway, "upstream_error", "Mid-stream failure.")
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("Finish status = %d, want 200", status)
		}
		tail := bytes.TrimPrefix(rec.Body.Bytes(), []byte("frame"))
		msg, err := eventstream.NewDecoder().Decode(bytes.NewReader(tail), nil)
		if err != nil {
			t.Fatalf("decode EventStream exception: %v", err)
		}
		if msg.Headers.Get(":message-type") != eventstream.StringValue("exception") ||
			msg.Headers.Get(":content-type") != eventstream.StringValue("application/json") ||
			msg.Headers.Get(":exception-type") != eventstream.StringValue("internalServerException") {
			t.Fatalf("unexpected exception headers: %+v", msg.Headers)
		}
	})

	t.Run("wire.BedrockInvoke preserves non-empty upstream ContentType", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.BedrockInvoke, ContentType: "application/vnd.amazon.eventstream; charset=binary"}
		if err := sw.Emit([]byte("frame")); err != nil {
			t.Fatal(err)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/vnd.amazon.eventstream; charset=binary" {
			t.Fatalf("Content-Type = %q, want preserved upstream Content-Type", got)
		}
	})

	t.Run("MarkTerminalDelivered suppresses synthetic exception frame", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.BedrockInvoke}
		if err := sw.Emit([]byte("redacted-error-frame")); err != nil {
			t.Fatal(err)
		}
		sw.MarkTerminalDelivered()
		failure := ServerError(http.StatusBadGateway, "upstream_error", "Provider failed.")
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("Finish status = %d, want 200", status)
		}
		if got := rec.Body.String(); got != "redacted-error-frame" {
			t.Fatalf("body = %q, want only delivered terminal frame", got)
		}
	})

	t.Run("cancelled bedrock stream omits exception frame", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.BedrockInvoke, Committed: true}
		failure := ServerError(http.StatusBadGateway, "client_delivery_failed", "Client gone.")
		if status := sw.Finish(failure, true); status != 0 {
			t.Fatalf("Finish status = %d, want 0", status)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("expected no exception frame on cancellation, got %d bytes", rec.Body.Len())
		}
	})
}

func TestSurfaceErrorHTTP408And409Mappings(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		err               *Error
		wantGeminiStatus  string
		wantAnthropicType string
		wantOpenAIType    string
		wantBedrockHeader string
	}{
		{
			name:              "408 StagingError timeout",
			err:               StagingError(&staging.Error{Kind: staging.Timeout, Message: "Multipart body timed out."}),
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name: "408 BodyReadError timeout",
			err: &Error{
				Status:  http.StatusRequestTimeout,
				Type:    "invalid_request_error",
				Code:    "request_timeout",
				Message: "The request body was not received within the deadline.",
			},
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name:              "408 ServerError timeout",
			err:               ServerError(http.StatusRequestTimeout, "request_timeout", "Request timed out."),
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name: "408 empty type timeout",
			err: &Error{
				Status:  http.StatusRequestTimeout,
				Code:    "client_timeout",
				Message: "Client timed out.",
			},
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name: "408 custom non-server type preserved on OpenAI",
			err: &Error{
				Status:  http.StatusRequestTimeout,
				Type:    "custom_timeout_error",
				Code:    "client_timeout",
				Message: "Client timed out.",
			},
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "custom_timeout_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name:              "409 ServerError conflict",
			err:               ServerError(http.StatusConflict, "resource_transition", "The upload session has failed."),
			wantGeminiStatus:  "ABORTED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ConflictException",
		},
		{
			name: "409 empty type conflict",
			err: &Error{
				Status:  http.StatusConflict,
				Code:    "state_conflict",
				Message: "Resource state conflict.",
			},
			wantGeminiStatus:  "ABORTED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ConflictException",
		},
		{
			name: "409 custom non-server type preserved on OpenAI",
			err: &Error{
				Status:  http.StatusConflict,
				Type:    "conflict_error",
				Code:    "state_conflict",
				Message: "Resource state conflict.",
			},
			wantGeminiStatus:  "ABORTED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "conflict_error",
			wantBedrockHeader: "ConflictException",
		},
		{
			name: "409 canonical Bedrock ConflictException passthrough",
			err: &Error{
				Status:  http.StatusConflict,
				Type:    "server_error",
				Code:    "ConflictException",
				Message: "Upstream conflict.",
			},
			wantGeminiStatus:  "ABORTED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ConflictException",
		},
		{
			name: "408 canonical Bedrock ModelTimeoutException passthrough",
			err: &Error{
				Status:  http.StatusRequestTimeout,
				Type:    "server_error",
				Code:    "ModelTimeoutException",
				Message: "Upstream model timeout.",
			},
			wantGeminiStatus:  "DEADLINE_EXCEEDED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ModelTimeoutException",
		},
		{
			name: "409 bedrockExceptionByCode overrides status fallback",
			err: &Error{
				Status:  http.StatusConflict,
				Type:    "server_error",
				Code:    "policy_conflict",
				Message: "Policy conflict.",
			},
			wantGeminiStatus:  "ABORTED",
			wantAnthropicType: "invalid_request_error",
			wantOpenAIType:    "invalid_request_error",
			wantBedrockHeader: "ValidationException",
		},
	}

	assertGemini := func(t *testing.T, body []byte, failure *Error, wantStatus string) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error object, got %v", got)
		}
		if errObj["code"] != float64(failure.Status) {
			t.Fatalf("error.code = %v, want %d", errObj["code"], failure.Status)
		}
		if errObj["status"] != wantStatus {
			t.Fatalf("error.status = %v, want %q", errObj["status"], wantStatus)
		}
		if errObj["message"] != failure.Message {
			t.Fatalf("error.message = %v, want %q", errObj["message"], failure.Message)
		}
		details, ok := errObj["details"].([]any)
		if !ok || len(details) != 1 {
			t.Fatalf("error.details = %v, want 1 detail", errObj["details"])
		}
		detail, ok := details[0].(map[string]any)
		if !ok || detail["reason"] != failure.Code {
			t.Fatalf("details[0].reason = %v, want %q", detail, failure.Code)
		}
	}

	assertAnthropic := func(t *testing.T, body []byte, failure *Error, wantType string) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if got["type"] != "error" {
			t.Fatalf("top-level type = %v, want error", got["type"])
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error object, got %v", got)
		}
		if errObj["type"] != wantType {
			t.Fatalf("error.type = %v, want %q", errObj["type"], wantType)
		}
		if errObj["code"] != failure.Code || errObj["message"] != failure.Message {
			t.Fatalf("error body = %v, want code=%q message=%q", errObj, failure.Code, failure.Message)
		}
	}

	assertOpenAI := func(t *testing.T, body []byte, failure *Error, wantType string) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error object, got %v", got)
		}
		if errObj["type"] != wantType {
			t.Fatalf("error.type = %v, want %q", errObj["type"], wantType)
		}
		if errObj["code"] != failure.Code || errObj["message"] != failure.Message {
			t.Fatalf("error body = %v, want code=%q message=%q", errObj, failure.Code, failure.Message)
		}
	}

	assertBedrockBody := func(t *testing.T, body []byte, failure *Error) {
		t.Helper()
		var got map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if got["message"] != failure.Message || got["code"] != failure.Code {
			t.Fatalf("body = %v, want message=%q code=%q", got, failure.Message, failure.Code)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			t.Run("gemini/SurfaceBody", func(t *testing.T) {
				assertGemini(t, tc.err.SurfaceBody("gemini"), tc.err, tc.wantGeminiStatus)
			})
			t.Run("gemini/WriteSurfaceError", func(t *testing.T) {
				rec := httptest.NewRecorder()
				WriteSurfaceError(rec, tc.err, "gemini")
				if rec.Code != tc.err.Status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
				}
				assertGemini(t, rec.Body.Bytes(), tc.err, tc.wantGeminiStatus)
			})

			t.Run("anthropic/SurfaceBody", func(t *testing.T) {
				assertAnthropic(t, tc.err.SurfaceBody("anthropic"), tc.err, tc.wantAnthropicType)
			})
			t.Run("anthropic/WriteSurfaceError", func(t *testing.T) {
				rec := httptest.NewRecorder()
				WriteSurfaceError(rec, tc.err, "anthropic")
				if rec.Code != tc.err.Status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
				}
				assertAnthropic(t, rec.Body.Bytes(), tc.err, tc.wantAnthropicType)
			})

			t.Run("openai/SurfaceBody", func(t *testing.T) {
				assertOpenAI(t, tc.err.SurfaceBody("openai"), tc.err, tc.wantOpenAIType)
			})
			t.Run("openai/WriteSurfaceError", func(t *testing.T) {
				rec := httptest.NewRecorder()
				WriteSurfaceError(rec, tc.err, "openai")
				if rec.Code != tc.err.Status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
				}
				assertOpenAI(t, rec.Body.Bytes(), tc.err, tc.wantOpenAIType)
			})

			t.Run("bedrock/SurfaceBody", func(t *testing.T) {
				assertBedrockBody(t, tc.err.SurfaceBody("bedrock"), tc.err)
			})
			t.Run("bedrock/WriteSurfaceError", func(t *testing.T) {
				rec := httptest.NewRecorder()
				WriteSurfaceError(rec, tc.err, "bedrock")
				if rec.Code != tc.err.Status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.err.Status)
				}
				if got := rec.Header().Get("X-Amzn-Errortype"); got != tc.wantBedrockHeader {
					t.Fatalf("X-Amzn-Errortype = %q, want %q", got, tc.wantBedrockHeader)
				}
				assertBedrockBody(t, rec.Body.Bytes(), tc.err)
			})
		})
	}
}

func TestStreamWriterGeminiInteractionsErrorFraming(t *testing.T) {
	t.Parallel()
	failure := ServerError(http.StatusBadGateway, "interaction_incomplete", "The Interaction stream ended before its terminal contract.")

	assertInteractionsErrorEvent := func(t *testing.T, body string) {
		t.Helper()
		if strings.Count(body, "event: error\n") != 1 {
			t.Fatalf("expected 1 event: error frame, got body: %q", body)
		}
		_, rest, found := strings.Cut(body, "event: error\ndata: ")
		if !found {
			t.Fatalf("missing event: error data line in %q", body)
		}
		line, _, _ := strings.Cut(rest, "\n")
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &got); err != nil {
			t.Fatalf("invalid JSON payload %q: %v", line, err)
		}
		if got["event_type"] != "error" {
			t.Fatalf("event_type = %v, want error", got["event_type"])
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok {
			t.Fatalf("expected error object, got %v", got)
		}
		if errObj["code"] != failure.Code || errObj["message"] != failure.Message {
			t.Fatalf("unexpected error object: %v", errObj)
		}
	}

	t.Run("StreamBody(wire.GeminiInteractions) formats Interactions ErrorEvent", func(t *testing.T) {
		t.Parallel()
		var got map[string]any
		if err := json.Unmarshal(failure.StreamBody(wire.GeminiInteractions), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if got["event_type"] != "error" {
			t.Fatalf("event_type = %v, want error", got["event_type"])
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok || errObj["code"] != failure.Code || errObj["message"] != failure.Message {
			t.Fatalf("unexpected error body: %v", got)
		}
	})

	t.Run("committed wire.GeminiInteractions emits event: error frame", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("data: {\"event_type\":\"interaction.start\",\"interaction\":{\"id\":\"turn\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		assertInteractionsErrorEvent(t, rec.Body.String())
	})

	t.Run("committed wire.GeminiInteractions suppresses duplicate after error event_type", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("data: {\"event_type\":\"error\",\"error\":{\"code\":\"upstream\",\"message\":\"failed\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected duplicate error frame: %q", rec.Body.String())
		}
	})

	t.Run("committed wire.GeminiInteractions suppresses duplicate after interaction.complete", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("data: {\"event_type\":\"interaction.complete\",\"interaction\":{\"id\":\"turn\",\"status\":\"completed\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected error frame after interaction.complete: %q", rec.Body.String())
		}
	})

	t.Run("committed wire.GeminiInteractions suppresses duplicate after event: interaction.complete header", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("event: interaction.complete\ndata: {\"interaction\":{\"id\":\"turn\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected error frame after event: interaction.complete: %q", rec.Body.String())
		}
	})

	t.Run("committed wire.GeminiInteractions suppresses duplicate after event: error header", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("event: error\ndata: {\"event_type\":\"error\",\"error\":{\"message\":\"failed\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Count(rec.Body.String(), "event: error\n") != 1 {
			t.Fatalf("unexpected duplicate event: error frame: %q", rec.Body.String())
		}
	})

	t.Run("uncommitted wire.GeminiInteractions keeps unary Gemini error envelope", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if status := sw.Finish(failure, false); status != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", status)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if _, hasEventType := got["event_type"]; hasEventType {
			t.Fatalf("unary Gemini error should not have event_type: %v", got)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok || errObj["code"] != float64(http.StatusBadGateway) || errObj["status"] != "INTERNAL" {
			t.Fatalf("unexpected unary Gemini error envelope: %v", got)
		}
	})

	t.Run("committed wire.GeminiStream keeps Gemini SurfaceBody without event: error", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiStream}
		if err := sw.Emit([]byte("data: {\"candidates\":[]}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		body := rec.Body.String()
		if strings.Contains(body, "event: error\n") {
			t.Fatalf("wire.GeminiStream should not emit event: error: %q", body)
		}
		_, data, found := strings.CutLast(body, "data: ")
		if !found {
			t.Fatalf("missing data frame: %q", body)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok || errObj["code"] != float64(http.StatusBadGateway) {
			t.Fatalf("wire.GeminiStream should keep Gemini SurfaceBody, got %v", got)
		}
	})

	t.Run("cancelled committed stream omits error frame and returns status 0", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		if err := sw.Emit([]byte("data: {\"event_type\":\"interaction.start\",\"interaction\":{\"id\":\"turn\"}}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, true); status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("cancelled stream must not emit error frame: %q", rec.Body.String())
		}
	})

	t.Run("JSONArray frames multi-chunk SSE payloads as valid JSON array with per-chunk flush", func(t *testing.T) {
		t.Parallel()
		rec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
		sw := &StreamWriter{W: rec, Family: wire.GeminiStream, JSONArray: true}
		if err := sw.Emit([]byte(": keepalive\n\n")); err != nil {
			t.Fatal(err)
		}
		if sw.Committed || rec.flushes != 0 {
			t.Fatalf("comment-only frame should not commit or flush: committed=%v flushes=%d", sw.Committed, rec.flushes)
		}
		if err := sw.Emit([]byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"hi\"}]}}]}\n\n")); err != nil {
			t.Fatal(err)
		}
		if rec.flushes != 1 {
			t.Fatalf("flushes after chunk 1 = %d, want 1", rec.flushes)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want application/json; charset=utf-8", ct)
		}
		if err := sw.Emit([]byte("data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\"}]}\n\n")); err != nil {
			t.Fatal(err)
		}
		if rec.flushes != 2 {
			t.Fatalf("flushes after chunk 2 = %d, want 2", rec.flushes)
		}
		if status := sw.Finish(nil, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if rec.flushes != 3 {
			t.Fatalf("flushes after Finish = %d, want 3", rec.flushes)
		}
		body := rec.Body.String()
		if strings.Contains(body, "data:") {
			t.Fatalf("JSONArray response must not contain SSE data prefix: %q", body)
		}
		var chunks []map[string]any
		if err := json.Unmarshal([]byte(body), &chunks); err != nil {
			t.Fatalf("invalid JSON array %q: %v", body, err)
		}
		if len(chunks) != 2 {
			t.Fatalf("chunks len = %d, want 2", len(chunks))
		}
	})

	t.Run("JSONArray committed failure appends Gemini error object and closes array without SSE framing", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiStream, JSONArray: true}
		if err := sw.Emit([]byte("data: {\"candidates\":[{\"index\":0}]}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		body := rec.Body.String()
		if strings.Contains(body, "data:") {
			t.Fatalf("JSONArray committed error must not contain SSE data prefix: %q", body)
		}
		var items []map[string]any
		if err := json.Unmarshal([]byte(body), &items); err != nil {
			t.Fatalf("invalid JSON array %q: %v", body, err)
		}
		if len(items) != 2 {
			t.Fatalf("items len = %d, want 2 (%q)", len(items), body)
		}
		errObj, ok := items[1]["error"].(map[string]any)
		if !ok || errObj["code"] != float64(http.StatusBadGateway) {
			t.Fatalf("expected Gemini error object as second element, got %v", items[1])
		}
	})

	t.Run("JSONArray uncommitted failure returns unary Gemini error envelope", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiStream, JSONArray: true}
		if status := sw.Finish(failure, false); status != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", status)
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		errObj, ok := got["error"].(map[string]any)
		if !ok || errObj["code"] != float64(http.StatusBadGateway) {
			t.Fatalf("unexpected unary Gemini error: %v", got)
		}
	})

	t.Run("JSONArray cancelled committed stream returns status 0 without error element", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiStream, JSONArray: true}
		if err := sw.Emit([]byte("data: {\"candidates\":[]}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, true); status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if strings.Contains(rec.Body.String(), `"error"`) {
			t.Fatalf("cancelled stream must not emit error object: %q", rec.Body.String())
		}
	})
}

type flushCountingRecorder struct {
	*httptest.ResponseRecorder
	flushes int
}

func (f *flushCountingRecorder) Flush() {
	f.flushes++
	f.ResponseRecorder.Flush()
}

func TestHeaderListCapacityAndBudget(t *testing.T) {
	t.Parallel()
	var (
		buf  HeaderBuffer
		list HeaderList
	)
	resetAt := time.Date(2026, 12, 27, 1, 2, 3, 0, time.UTC)
	state := limits.RateState{
		RequestLimit:     1000,
		RequestRemaining: 999,
		TokenLimit:       500000,
		TokenRemaining:   499000,
		ResetAt:          resetAt,
	}
	text := list.Rate(buf[:0], "anthropic", state, 30*time.Second)
	text = list.Integer(text, "X-Olp-Attempts", 4)
	text = list.Integer(text, "X-Olp-Retries", 2)
	text = list.Integer(text, "X-Olp-Fallbacks", 1)
	text = list.Str(text, "X-Olp-Fallback-Reason", "exhausted,context_window,content_filter,rate_limit,budget")
	text = list.Integer(text, "X-Olp-Overhead-Duration-Ms", 42)
	text = list.Str(text, "X-Olp-Route-Revision", "01955555-5555-7555-8555-555555555555")
	text = list.Str(text, "X-Olp-Provider", "anthropic")
	text = list.Str(text, "X-Olp-Upstream-Model", "us.anthropic.claude-sonnet-4-20250514-v1:0")
	text = list.Str(text, "X-Olp-Cost", "0.00125")

	if len(text) > len(buf) {
		t.Fatalf("serialized headers used %d bytes, exceeding HeaderBuffer capacity %d", len(text), len(buf))
	}
	if list.count != maxResponseHeaders {
		t.Fatalf("list.count = %d, want %d", list.count, maxResponseHeaders)
	}

	h := make(http.Header)
	list.Apply(h, text)
	want := map[string]string{
		"Anthropic-Ratelimit-Requests-Limit":     "1000",
		"Anthropic-Ratelimit-Requests-Remaining": "999",
		"Anthropic-Ratelimit-Requests-Reset":     "2026-12-27T01:02:03Z",
		"Anthropic-Ratelimit-Tokens-Limit":       "500000",
		"Anthropic-Ratelimit-Tokens-Remaining":   "499000",
		"Anthropic-Ratelimit-Tokens-Reset":       "2026-12-27T01:02:03Z",
		"X-Olp-Attempts":                         "4",
		"X-Olp-Retries":                          "2",
		"X-Olp-Fallbacks":                        "1",
		"X-Olp-Fallback-Reason":                  "exhausted,context_window,content_filter,rate_limit,budget",
		"X-Olp-Overhead-Duration-Ms":             "42",
		"X-Olp-Route-Revision":                   "01955555-5555-7555-8555-555555555555",
		"X-Olp-Provider":                         "anthropic",
		"X-Olp-Upstream-Model":                   "us.anthropic.claude-sonnet-4-20250514-v1:0",
		"X-Olp-Cost":                             "0.00125",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("header %s = %q, want %q", k, got, v)
		}
	}
}

func TestExposedHeadersIncludesFailoverTelemetry(t *testing.T) {
	t.Parallel()
	required := []string{
		"X-Request-Id",
		"X-OLP-Attempts",
		"X-OLP-Retries",
		"X-OLP-Fallbacks",
		"X-OLP-Fallback-Reason",
		"X-OLP-Overhead-Duration-Ms",
		"X-OLP-Route-Revision",
		"X-OLP-Provider",
		"X-OLP-Upstream-Model",
		"X-OLP-Cost",
	}
	guide, err := os.ReadFile("../../../docs/develop/gateway.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range required {
		if !bytes.Contains(guide, []byte("`"+header+"`")) {
			t.Errorf("docs/develop/gateway.md missing %s", header)
		}
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		got := ExposedHeaders(req)
		for _, header := range required {
			if !strings.Contains(got, header) {
				t.Errorf("ExposedHeaders(%s) missing %q in %q", path, header, got)
			}
		}
	}
}

func TestStreamWriterErrorHeaderCallback(t *testing.T) {
	t.Parallel()
	failure := ServerError(http.StatusBadGateway, "upstream_unavailable", "All attempts failed.")

	t.Run("uncommitted error invokes Error callback before WriteSurfaceError", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		called := false
		sw := &StreamWriter{
			W:      rec,
			Family: wire.Chat,
			Headers: &StreamHeaders{
				Error: func(h http.Header) {
					called = true
					h.Set("X-Olp-Attempts", "3")
				},
			},
		}
		if status := sw.Finish(failure, false); status != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", status)
		}
		if !called {
			t.Fatal("expected Error callback to be invoked")
		}
		if got := rec.Header().Get("X-Olp-Attempts"); got != "3" {
			t.Fatalf("X-Olp-Attempts = %q, want 3", got)
		}
	})

	t.Run("committed error does not invoke Error callback", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		called := false
		sw := &StreamWriter{
			W:      rec,
			Family: wire.Chat,
			Headers: &StreamHeaders{
				Error: func(http.Header) { called = true },
			},
		}
		if err := sw.Emit([]byte("data: {\"id\":\"chatcmpl-1\"}\n\n")); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if called {
			t.Fatal("Error callback must not run on committed stream")
		}
	})

	t.Run("cancelled uncommitted error does not invoke Error callback", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		called := false
		sw := &StreamWriter{
			W:      rec,
			Family: wire.Chat,
			Headers: &StreamHeaders{
				Error: func(http.Header) { called = true },
			},
		}
		if status := sw.Finish(failure, true); status != 0 {
			t.Fatalf("status = %d, want 0", status)
		}
		if called {
			t.Fatal("Error callback must not run on cancelled stream")
		}
	})
}

func TestScanSSEFrame(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		frame      string
		wantEvents []string
		wantData   []string
	}{
		{
			name:       "CRLF endings and blank separator",
			frame:      "event: response.created\r\ndata: {\"type\":\"response.created\"}\r\n\r\nevent: error \r\ndata: {\"type\":\"error\"}\r\n\r\n",
			wantEvents: []string{"response.created", "error"},
			wantData:   []string{`{"type":"response.created"}`, `{"type":"error"}`},
		},
		{
			name:       "multiline data payload joined with newline",
			frame:      "event: response.failed\ndata: {\ndata:   \"type\": \"response.failed\",\ndata:   \"sequence_number\": 3\ndata: }\n\n",
			wantEvents: []string{"response.failed"},
			wantData:   []string{"{\n  \"type\": \"response.failed\",\n  \"sequence_number\": 3\n}"},
		},
		{
			name:       "empty data lines still flush",
			frame:      "data:\n\ndata: \n\n",
			wantEvents: nil,
			wantData:   []string{"", ""},
		},
		{
			name:       "frame without trailing newline flushes final event",
			frame:      "event: interaction.complete\ndata: {\"event_type\":\"interaction.complete\"}",
			wantEvents: []string{"interaction.complete"},
			wantData:   []string{`{"event_type":"interaction.complete"}`},
		},
		{
			name:       "CRLF frame without trailing newline",
			frame:      "data: line1\r\ndata: line2",
			wantEvents: nil,
			wantData:   []string{"line1\nline2"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotEvents, gotData []string
			scanSSEFrame(
				[]byte(tc.frame),
				func(name []byte) { gotEvents = append(gotEvents, string(name)) },
				func(data []byte) { gotData = append(gotData, string(data)) },
			)
			if !slices.Equal(gotEvents, tc.wantEvents) {
				t.Errorf("events = %#v, want %#v", gotEvents, tc.wantEvents)
			}
			if !slices.Equal(gotData, tc.wantData) {
				t.Errorf("data = %#v, want %#v", gotData, tc.wantData)
			}
		})
	}

	t.Run("nil callbacks do not panic", func(t *testing.T) {
		t.Parallel()
		scanSSEFrame([]byte("event: error\ndata: {}\n\n"), nil, nil)
	})
}

func TestStreamWriterSSEFrameEdgeCases(t *testing.T) {
	t.Parallel()
	failure := ServerError(http.StatusBadGateway, "upstream_failed", "Stream failed.")

	t.Run("wire.Responses CRLF, multiline data, empty data, and no trailing newline", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Responses}
		// Event 1 (CRLF + multiline JSON): explicit sequence_number 2 -> nextSequence = 3
		// Event 2 (empty data: line): non-JSON empty payload -> nextSequence = 4
		// Event 3 (no trailing newline): implicit sequence -> nextSequence = 5
		frame := "event: response.created\r\n" +
			"data: {\r\n" +
			"data:   \"type\": \"response.created\",\r\n" +
			"data:   \"sequence_number\": 2\r\n" +
			"data: }\r\n\r\n" +
			"data:\r\n\r\n" +
			"event: response.output_text.delta\r\n" +
			"data: {\"type\":\"response.output_text.delta\"}"
		if err := sw.Emit([]byte(frame)); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		_, data, found := strings.Cut(rec.Body.String(), "event: error\ndata: ")
		if !found {
			t.Fatalf("missing event: error frame in %q", rec.Body.String())
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", data, err)
		}
		if seq, ok := got["sequence_number"].(float64); !ok || seq != 5 {
			t.Fatalf("sequence_number = %v (%T), want 5", got["sequence_number"], got["sequence_number"])
		}
	})

	t.Run("wire.GeminiInteractions CRLF multiline data without trailing newline suppresses duplicate error", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.GeminiInteractions}
		frame := "data: {\r\n" +
			"data:   \"event_type\": \"interaction.complete\"\r\n" +
			"data: }"
		if err := sw.Emit([]byte(frame)); err != nil {
			t.Fatal(err)
		}
		if status := sw.Finish(failure, false); status != http.StatusOK {
			t.Fatalf("status = %d, want 200", status)
		}
		if strings.Contains(rec.Body.String(), "event: error\n") {
			t.Fatalf("unexpected duplicate event: error after multiline interaction.complete: %q", rec.Body.String())
		}
	})
}

func TestWriteSurfaceErrorNonResettingAndSupplyRetryHeaders(t *testing.T) {
	t.Parallel()
	surfaces := []string{"openai", "anthropic", "gemini", "bedrock"}

	for _, surface := range surfaces {
		t.Run(surface+"/permanent lifetime exhaustion omits Retry-After and sets X-Should-Retry false", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			WriteSurfaceError(rec, &Error{
				Status:     http.StatusTooManyRequests,
				Type:       "rate_limit_error",
				Code:       "budget_exhausted",
				Message:    "The API key cost budget was exhausted. Unpriced attempts accrue 0.",
				NoRetry:    true,
				RetryAfter: time.Hour, // must be suppressed whenever NoRetry is true
			}, surface)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", rec.Code)
			}
			if got := rec.Header().Get("X-Should-Retry"); got != "false" {
				t.Fatalf("X-Should-Retry = %q, want %q", got, "false")
			}
			if got := rec.Header().Get("Retry-After"); got != "" {
				t.Fatalf("Retry-After = %q, want empty when NoRetry is true", got)
			}
		})

		t.Run(surface+"/pending-lease contention emits Retry-After without X-Should-Retry", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			WriteSurfaceError(rec, &Error{
				Status:     http.StatusTooManyRequests,
				Type:       "rate_limit_error",
				Code:       "budget_exhausted",
				Message:    "The API key cost budget cannot cover this request's estimated cost.",
				RetryAfter: time.Second,
			}, surface)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", rec.Code)
			}
			if got := rec.Header().Get("X-Should-Retry"); got != "" {
				t.Fatalf("X-Should-Retry = %q, want empty", got)
			}
			if got := rec.Header().Get("Retry-After"); got != "1" {
				t.Fatalf("Retry-After = %q, want %q", got, "1")
			}
		})

		t.Run(surface+"/supply_budget_exhausted 503 emits Retry-After", func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			err := ServerError(http.StatusServiceUnavailable, "supply_budget_exhausted", "The spend cap of the route serving this request is exhausted.")
			err.RetryAfter = 45 * time.Second
			WriteSurfaceError(rec, err, surface)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if got := rec.Header().Get("X-Should-Retry"); got != "" {
				t.Fatalf("X-Should-Retry = %q, want empty", got)
			}
			if got := rec.Header().Get("Retry-After"); got != "45" {
				t.Fatalf("Retry-After = %q, want %q", got, "45")
			}
		})
	}
}

func TestUnaryErrorGuideFollowsSurfaceBodies(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../docs/use/compatibility.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{http.StatusRequestTimeout, http.StatusConflict} {
		failure := ServerError(status, "example", "example")
		row := "| " + strconv.Itoa(status) + " |"
		for _, surface := range []string{"openai", "anthropic", "gemini"} {
			var body struct{ Error struct{ Type, Status string } }
			if err := json.Unmarshal(failure.SurfaceBody(surface), &body); err != nil {
				t.Fatal(err)
			}
			value := body.Error.Type
			if surface == "gemini" {
				value = body.Error.Status
			}
			row += " `" + value + "` |"
		}
		if !strings.Contains(string(raw), row) {
			t.Errorf("docs/use/compatibility.md missing %s", row)
		}
	}
}

func TestIsCanonicalBedrockException(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code string
		want bool
	}{
		{"ModelErrorException", true},
		{"ModelTimeoutException", true},
		{"ServiceQuotaExceededException", true},
		{"ModelNotReadyException", true},
		{"ThrottlingException", true},
		{"Invalid", true},
		{"ModelV2Exception", true},
		{"", false},
		{"A", false},
		{"HTTP500", false},
		{"INTERNAL", false},
		{"upstream_rejected", false},
		{"modelErrorException", false},
		{"Model_Error", false},
		{"Model-Error", false},
		{"424Error", false},
	}
	for _, tc := range cases {
		if got := IsCanonicalBedrockException(tc.code); got != tc.want {
			t.Errorf("IsCanonicalBedrockException(%q) = %v, want %v", tc.code, got, tc.want)
		}
	}
}

func TestUpstreamOverloadSurfaceProjection(t *testing.T) {
	t.Parallel()

	overload := ServerError(StatusOverloaded, "upstream_overloaded", "The upstream provider is temporarily overloaded.")
	overload.RetryAfter = 12 * time.Second

	t.Run("anthropic writes HTTP 529 with overloaded_error and Retry-After", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		WriteSurfaceError(rec, overload, "anthropic")
		if rec.Code != StatusOverloaded {
			t.Fatalf("status = %d, want 529", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "12" {
			t.Fatalf("Retry-After = %q, want 12", got)
		}
		var body struct {
			Type  string `json:"type"`
			Error struct {
				Type    string `json:"type"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body.Type != "error" || body.Error.Type != "overloaded_error" || body.Error.Code != "upstream_overloaded" {
			t.Fatalf("unexpected anthropic overload body: %+v", body)
		}
	})

	t.Run("openai projects HTTP 529 to 503 server_error with Retry-After", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		WriteSurfaceError(rec, overload, "openai")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "12" {
			t.Fatalf("Retry-After = %q, want 12", got)
		}
		var body struct {
			Error struct {
				Type    string `json:"type"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body.Error.Type != "server_error" || body.Error.Code != "upstream_overloaded" {
			t.Fatalf("unexpected openai overload body: %+v", body)
		}
	})

	t.Run("gemini projects HTTP 529 to 503 UNAVAILABLE with Retry-After", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		WriteSurfaceError(rec, overload, "gemini")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "12" {
			t.Fatalf("Retry-After = %q, want 12", got)
		}
		var body struct {
			Error struct {
				Code    int    `json:"code"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body.Error.Code != http.StatusServiceUnavailable || body.Error.Status != "UNAVAILABLE" {
			t.Fatalf("unexpected gemini overload body: %+v", body)
		}
	})

	t.Run("bedrock projects HTTP 529 to 503 ServiceUnavailableException with Retry-After", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		WriteSurfaceError(rec, overload, "bedrock")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "12" {
			t.Fatalf("Retry-After = %q, want 12", got)
		}
		if got := rec.Header().Get("X-Amzn-Errortype"); got != "ServiceUnavailableException" {
			t.Fatalf("X-Amzn-Errortype = %q, want ServiceUnavailableException", got)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if body["code"] != "upstream_overloaded" {
			t.Fatalf("body.code = %v, want upstream_overloaded", body["code"])
		}
	})

	t.Run("gateway-originated 503 faults remain HTTP 503 on anthropic", func(t *testing.T) {
		t.Parallel()
		for _, err := range []*Error{
			ServerError(http.StatusServiceUnavailable, "authority_unavailable", "Key authority is unavailable; retry shortly."),
			ServerError(http.StatusServiceUnavailable, "distributed_limits_unavailable", "Request limits cannot be enforced right now; retry shortly."),
			Overloaded,
		} {
			rec := httptest.NewRecorder()
			WriteSurfaceError(rec, err, "anthropic")
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s status = %d, want 503", err.Code, rec.Code)
			}
		}
	})

	t.Run("committed anthropic StreamBody and StreamWriter render overloaded_error for 529", func(t *testing.T) {
		t.Parallel()
		var direct struct {
			Type  string `json:"type"`
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(overload.StreamBody(wire.Anthropic), &direct); err != nil {
			t.Fatalf("invalid StreamBody JSON: %v", err)
		}
		if direct.Type != "error" || direct.Error.Type != "overloaded_error" || direct.Error.Code != "upstream_overloaded" {
			t.Fatalf("StreamBody(wire.Anthropic) = %+v, want overloaded_error", direct)
		}

		rec := httptest.NewRecorder()
		sw := &StreamWriter{W: rec, Family: wire.Anthropic, Committed: true}
		if status := sw.Finish(overload, false); status != http.StatusOK {
			t.Fatalf("Finish status = %d, want 200", status)
		}
		_, data, found := strings.Cut(rec.Body.String(), "event: error\ndata: ")
		if !found {
			t.Fatalf("missing anthropic SSE error frame in %q", rec.Body.String())
		}
		var streamed struct {
			Type  string `json:"type"`
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &streamed); err != nil {
			t.Fatalf("invalid streamed JSON: %v", err)
		}
		if streamed.Type != "error" || streamed.Error.Type != "overloaded_error" || streamed.Error.Code != "upstream_overloaded" {
			t.Fatalf("committed anthropic stream payload = %+v, want overloaded_error", streamed)
		}
	})

	t.Run("uncommitted StreamWriter returns projected status for 529", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			family     wire.Format
			wantStatus int
		}{
			{wire.Anthropic, StatusOverloaded},
			{wire.Chat, http.StatusServiceUnavailable},
			{wire.Gemini, http.StatusServiceUnavailable},
			{wire.Bedrock, http.StatusServiceUnavailable},
		} {
			rec := httptest.NewRecorder()
			sw := &StreamWriter{W: rec, Family: tc.family}
			if got := sw.Finish(overload, false); got != tc.wantStatus || rec.Code != tc.wantStatus {
				t.Fatalf("family %s Finish = %d (rec=%d), want %d", tc.family, got, rec.Code, tc.wantStatus)
			}
		}
	})
}
