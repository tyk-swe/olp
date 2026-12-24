package connectors_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func TestBedrockRejectionParsing(t *testing.T) {
	t.Parallel()
	cfg := connectors.Config{Kind: connectors.KindBedrock}

	for _, tc := range []struct {
		name    string
		status  int
		headers http.Header
		body    string
		want    *wire.UpstreamError
	}{
		{
			name:    "header with coral URI suffix and lowercase message",
			status:  http.StatusBadRequest,
			headers: http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"}},
			body:    `{"message":"The provided model identifier is invalid."}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ValidationException", Message: "The provided model identifier is invalid."},
		},
		{
			name:    "header with namespace prefix and lowercase message",
			status:  http.StatusTooManyRequests,
			headers: http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}},
			body:    `{"message":"Too many requests, please wait before trying again."}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ThrottlingException", Message: "Too many requests, please wait before trying again."},
		},
		{
			name:    "header with namespace prefix and URI suffix containing fragment",
			status:  http.StatusBadRequest,
			headers: http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/#frag"}},
			body:    `{"message":"Input is too long for requested model."}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ValidationException", Message: "Input is too long for requested model."},
		},
		{
			name:    "capitalized Message key with header",
			status:  http.StatusForbidden,
			headers: http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:    `{"Message":"User is not authorized to perform: bedrock:InvokeModel"}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "AccessDeniedException", Message: "User is not authorized to perform: bedrock:InvokeModel"},
		},
		{
			name:   "fallback to __type when X-Amzn-Errortype is absent",
			status: http.StatusBadRequest,
			body:   `{"__type":"com.amazonaws.bedrock#ModelNotReadyException","message":"Model is not ready."}`,
			want:   &wire.UpstreamError{Type: "upstream_error", Code: "ModelNotReadyException", Message: "Model is not ready."},
		},
		{
			name:    "X-Amzn-Errortype takes precedence over __type",
			status:  http.StatusBadRequest,
			headers: http.Header{"X-Amzn-Errortype": {"ValidationException"}},
			body:    `{"__type":"com.amazonaws.bedrock#OtherException","Message":"Bad parameter"}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ValidationException", Message: "Bad parameter"},
		},
		{
			name:    "header code without JSON message",
			status:  http.StatusServiceUnavailable,
			headers: http.Header{"X-Amzn-Errortype": {"ServiceUnavailableException:http://internal.amazon.com/coral/"}},
			body:    `{}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ServiceUnavailableException"},
		},
		{
			name:   "message only without header or __type",
			status: http.StatusBadRequest,
			body:   `{"message":"Malformed input request"}`,
			want:   &wire.UpstreamError{Type: "upstream_error", Message: "Malformed input request"},
		},
		{
			name:   "fallback to OpenAI error envelope",
			status: http.StatusBadRequest,
			body:   `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"prompt invalid"}}`,
			want:   &wire.UpstreamError{Type: "invalid_request_error", Code: "invalid_prompt", Message: "prompt invalid"},
		},
		{
			name:   "unparseable body without header returns nil",
			status: http.StatusInternalServerError,
			body:   `not json`,
			want:   nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, got := cfg.Rejection(tc.status, tc.headers, []byte(tc.body))
			if status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("error = %+v, want %+v", got, tc.want)
			}
			if got != nil && *got != *tc.want {
				t.Fatalf("error = %+v, want %+v", *got, *tc.want)
			}
		})
	}
}

func TestNonBedrockRejectionParsing(t *testing.T) {
	t.Parallel()

	t.Run("sagemaker 424 unwraps original status and message", func(t *testing.T) {
		t.Parallel()
		cfg := connectors.Config{Kind: connectors.KindSageMaker}
		body := `{"OriginalStatusCode":400,"OriginalMessage":"{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"context_length_exceeded\",\"message\":\"too many tokens\"}}"}`
		status, got := cfg.Rejection(http.StatusFailedDependency, http.Header{"X-Amzn-Errortype": {"ModelError"}}, []byte(body))
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", status)
		}
		want := wire.UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: "too many tokens"}
		if got == nil || *got != want {
			t.Fatalf("error = %+v, want %+v", got, want)
		}
	})

	t.Run("sagemaker invalid 424 falls back to original status", func(t *testing.T) {
		t.Parallel()
		cfg := connectors.Config{Kind: connectors.KindSageMaker}
		status, got := cfg.Rejection(http.StatusFailedDependency, nil, []byte(`{"OriginalStatusCode":200,"OriginalMessage":"ok"}`))
		if status != http.StatusFailedDependency || got != nil {
			t.Fatalf("got status %d err %+v, want 424 nil", status, got)
		}
	})

	for _, tc := range []struct {
		name string
		kind connectors.Kind
		body string
		want wire.UpstreamError
	}{
		{
			name: "openai",
			kind: connectors.KindOpenAI,
			body: `{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"bad key"}}`,
			want: wire.UpstreamError{Type: "invalid_request_error", Code: "invalid_api_key", Message: "bad key"},
		},
		{
			name: "anthropic",
			kind: connectors.KindAnthropic,
			body: `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens invalid"}}`,
			want: wire.UpstreamError{Type: "invalid_request_error", Message: "max_tokens invalid"},
		},
		{
			name: "gemini",
			kind: connectors.KindGemini,
			body: `{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"bad argument"}}`,
			want: wire.UpstreamError{Code: "400", Type: "INVALID_ARGUMENT", Message: "bad argument"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := connectors.Config{Kind: tc.kind}
			status, got := cfg.Rejection(http.StatusBadRequest, nil, []byte(tc.body))
			if status != http.StatusBadRequest || got == nil || *got != tc.want {
				t.Fatalf("got status %d err %+v, want 400 %+v", status, got, tc.want)
			}
		})
	}

	t.Run("non-bedrock ignores top-level restJson1 message", func(t *testing.T) {
		t.Parallel()
		cfg := connectors.Config{Kind: connectors.KindOpenAI}
		status, got := cfg.Rejection(http.StatusBadRequest, http.Header{"X-Amzn-Errortype": {"ValidationException"}}, []byte(`{"message":"top level only"}`))
		if status != http.StatusBadRequest || got != nil {
			t.Fatalf("got status %d err %+v, want 400 nil", status, got)
		}
	})
}
