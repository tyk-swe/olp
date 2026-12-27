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

	t.Run("unreviewed openai_compatible ignores bare top-level message and detail", func(t *testing.T) {
		t.Parallel()
		for _, cfg := range []connectors.Config{
			{Kind: connectors.KindOpenAICompatible},
			{Kind: connectors.KindOpenAICompatible, VendorID: "groq"},
		} {
			for _, body := range []string{`{"message":"top level only"}`, `{"detail":"detail only"}`} {
				status, got := cfg.Rejection(http.StatusBadRequest, http.Header{"X-Amzn-Errortype": {"ValidationException"}}, []byte(body))
				if status != http.StatusBadRequest || got != nil {
					t.Fatalf("cfg=%+v body=%s: got status %d err %+v, want 400 nil", cfg, body, status, got)
				}
			}
		}
	})
}

func TestSageMakerNon424SmithyRejectionParsing(t *testing.T) {
	t.Parallel()
	cfg := connectors.Config{Kind: connectors.KindSageMaker}

	for _, tc := range []struct {
		name    string
		status  int
		headers http.Header
		body    string
		want    *wire.UpstreamError
	}{
		{
			name:    "X-Amzn-Errortype and lowercase message",
			status:  http.StatusBadRequest,
			headers: http.Header{"X-Amzn-Errortype": {"com.amazonaws.sagemaker#ValidationError:http://internal.amazon.com/coral/"}},
			body:    `{"message":"Endpoint my-ep of account 123 not found."}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ValidationError", Message: "Endpoint my-ep of account 123 not found."},
		},
		{
			name:    "ThrottlingException header with capitalized Message",
			status:  http.StatusBadRequest,
			headers: http.Header{"X-Amzn-Errortype": {"ThrottlingException:"}},
			body:    `{"Message":"Rate exceeded"}`,
			want:    &wire.UpstreamError{Type: "upstream_error", Code: "ThrottlingException", Message: "Rate exceeded"},
		},
		{
			name:   "__type fallback without header",
			status: http.StatusForbidden,
			body:   `{"__type":"com.amazonaws.sagemaker#AccessDeniedException","message":"Not authorized"}`,
			want:   &wire.UpstreamError{Type: "upstream_error", Code: "AccessDeniedException", Message: "Not authorized"},
		},
		{
			name:   "fallback to OpenAI envelope",
			status: http.StatusBadRequest,
			body:   `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too long"}}`,
			want:   &wire.UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: "too long"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, got := cfg.Rejection(tc.status, tc.headers, []byte(tc.body))
			if status != tc.status {
				t.Fatalf("status = %d, want %d", status, tc.status)
			}
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("error = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSageMakerClassificationSharesAWSSmithyRules(t *testing.T) {
	t.Parallel()
	rules := (connectors.Config{Kind: connectors.KindSageMaker}).Classification()
	var hasThrottling, hasAccessDenied bool
	for _, r := range rules {
		if r.Code == "ThrottlingException" && r.Class == "rate_limit" {
			hasThrottling = true
		}
		if r.Code == "AccessDeniedException" && r.Class == "credential" {
			hasAccessDenied = true
		}
	}
	if !hasThrottling || !hasAccessDenied {
		t.Fatalf("SageMaker Classification() = %+v, want ThrottlingException (rate_limit) and AccessDeniedException (credential)", rules)
	}
}

func TestVendorScopedRejectionParsing(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		cfg  connectors.Config
		body string
		want *wire.UpstreamError
	}{
		{
			name: "cohere vendor id top-level id and message",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "cohere"},
			body: `{"id":"req-123","message":"invalid api token"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "invalid api token"},
		},
		{
			name: "cohere-native-v2 vendor id top-level message",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "cohere-native-v2"},
			body: `{"message":"model not found"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "model not found"},
		},
		{
			name: "cohere-v2 profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "cohere-v2"},
			body: `{"id":"req-456","message":"too many tokens"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "too many tokens"},
		},
		{
			name: "cohere-embed-v2 profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "cohere-embed-v2"},
			body: `{"id":"req-789","message":"texts must not be empty"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "texts must not be empty"},
		},
		{
			name: "cohere-rerank-v2 profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "cohere-rerank-v2"},
			body: `{"id":"req-999","message":"documents required"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "documents required"},
		},
		{
			name: "cohere fallback to OpenAI error envelope",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "cohere"},
			body: `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"prompt too long"}}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: "prompt too long"},
		},
		{
			name: "mistral vendor id top-level error object",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"object":"error","message":"Prompt contains too many tokens","type":"invalid_request_error","param":null,"code":"context_length_exceeded"}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: "Prompt contains too many tokens"},
		},
		{
			name: "mistral numeric code",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"object":"error","message":"Too many tokens","type":"invalid_request_error","code":3200}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "3200", Message: "Too many tokens"},
		},
		{
			name: "mistral FastAPI string detail",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"detail":"Unauthorized"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "Unauthorized"},
		},
		{
			name: "mistral FastAPI validation detail array",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"detail":[{"loc":["body","messages"],"msg":"Field required","type":"missing"}]}`,
			want: &wire.UpstreamError{Type: "missing", Message: "Field required"},
		},
		{
			name: "mistral nested message.detail payload",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"object":"error","message":{"detail":[{"loc":["body","model"],"msg":"Invalid model","type":"value_error"}]},"type":"invalid_request_error","code":"1000"}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "1000", Message: "Invalid model"},
		},
		{
			name: "mistral-fim profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "mistral-fim"},
			body: `{"object":"error","message":"FIM prompt invalid","type":"invalid_request_error","code":"1001"}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "1001", Message: "FIM prompt invalid"},
		},
		{
			name: "mistral-ocr profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "mistral-ocr"},
			body: `{"detail":"Document URL unreachable"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "Document URL unreachable"},
		},
		{
			name: "mistral-files-batches profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "mistral-files-batches"},
			body: `{"object":"error","message":"Batch file invalid","type":"invalid_request_error","code":"1002"}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "1002", Message: "Batch file invalid"},
		},
		{
			name: "mistral fallback to OpenAI error envelope",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			body: `{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"bad key"}}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "invalid_api_key", Message: "bad key"},
		},
		{
			name: "voyage vendor id top-level detail string",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "voyage"},
			body: `{"detail":"Provided API key is invalid."}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "Provided API key is invalid."},
		},
		{
			name: "voyage-embeddings profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "voyage-embeddings"},
			body: `{"detail":"Request exceeds maximum token limit."}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "Request exceeds maximum token limit."},
		},
		{
			name: "voyage-rerank profile fallback without vendor id",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "voyage-rerank"},
			body: `{"detail":"documents list is empty"}`,
			want: &wire.UpstreamError{Type: "upstream_error", Message: "documents list is empty"},
		},
		{
			name: "voyage fallback to OpenAI error envelope",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "voyage"},
			body: `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too many tokens"}}`,
			want: &wire.UpstreamError{Type: "invalid_request_error", Code: "context_length_exceeded", Message: "too many tokens"},
		},
		{
			name: "voyage unparseable body returns nil",
			cfg:  connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "voyage"},
			body: `not json`,
			want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, got := tc.cfg.Rejection(http.StatusBadRequest, nil, []byte(tc.body))
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", status)
			}
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("error = %+v, want %+v", got, tc.want)
			}
		})
	}
}
