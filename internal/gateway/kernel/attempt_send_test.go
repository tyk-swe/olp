package kernel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestAttemptAcceptBedrockRestJSON1Rejection(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	endpoint, err := url.Parse("https://bedrock-runtime.us-east-1.amazonaws.com/model/anthropic.claude-3/converse")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("populates redacted upstream error and returns Bedrock message", func(t *testing.T) {
		t.Parallel()
		x := &Run{}
		x.Accounting.SensitiveRef().Add("AKIA-TEST-SECRET")
		run := attemptRun{
			server: &Executor{Now: func() time.Time { return now }},
			x:      x,
			state:  &attemptState{classifier: upstream.Classifier{ContextWindow: true}},
		}
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header: http.Header{
				"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/"},
			},
			Body: io.NopCloser(strings.NewReader(`{"message":"The input token count exceeds the limit for AKIA-TEST-SECRET."}`)),
		}
		_, end := run.accept(attemptSent{
			config:   connectors.Config{Kind: connectors.KindBedrock},
			fact:     events.AttemptFact{StartedAt: now.Add(-10 * time.Millisecond)},
			response: resp,
		}, endpoint)
		if end == nil || end.failure == nil {
			t.Fatal("expected attempt failure")
		}
		if end.class != ClassUpstreamClient {
			t.Fatalf("class = %q, want %q", end.class, ClassUpstreamClient)
		}
		if end.failure.upstream == nil {
			t.Fatal("expected populated AttemptFailure.upstream")
		}
		if end.failure.upstream.Code != "ValidationException" {
			t.Fatalf("code = %q, want ValidationException", end.failure.upstream.Code)
		}
		if strings.Contains(end.failure.upstream.Message, "AKIA-TEST-SECRET") {
			t.Fatalf("sensitive value leaked in upstream message: %q", end.failure.upstream.Message)
		}
		end.failure.class = end.class
		faultErr := end.failure.Fault()
		wantMsg := "The input token count exceeds the limit for [REDACTED]."
		if faultErr.Status != http.StatusBadRequest || faultErr.Message != wantMsg {
			t.Fatalf("fault = %+v, want status 400 message %q", faultErr, wantMsg)
		}
	})

	t.Run("declared classifier rule matches Bedrock X-Amzn-Errortype code", func(t *testing.T) {
		t.Parallel()
		run := attemptRun{
			server: &Executor{Now: func() time.Time { return now }},
			x:      &Run{},
			state: &attemptState{classifier: upstream.Classifier{
				ContextWindow: true,
				Declared: []upstream.Rule{
					{Status: http.StatusBadRequest, Code: "ThrottlingException", Class: upstream.RateLimit},
				},
			}},
		}
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header: http.Header{
				"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"},
				"Retry-After":      {"7"},
			},
			Body: io.NopCloser(strings.NewReader(`{"message":"Rate exceeded"}`)),
		}
		_, end := run.accept(attemptSent{
			config:   connectors.Config{Kind: connectors.KindBedrock},
			fact:     events.AttemptFact{StartedAt: now},
			response: resp,
		}, endpoint)
		if end == nil || end.failure == nil {
			t.Fatal("expected attempt failure")
		}
		if end.class != classRateLimit {
			t.Fatalf("class = %q, want %q", end.class, classRateLimit)
		}
		if end.failure.retryAfter != 7*time.Second {
			t.Fatalf("retryAfter = %v, want 7s", end.failure.retryAfter)
		}
	})

	t.Run("built-in rejection classifier matches context window and content filter codes from X-Amzn-Errortype", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			errorType string
			wantClass string
			wantCode  string
		}{
			{
				name:      "context window",
				errorType: "com.amazonaws.bedrock#ContextLengthExceeded:http://internal.amazon.com/coral/",
				wantClass: classContextWindow,
				wantCode:  "upstream_rejected",
			},
			{
				name:      "content filter",
				errorType: "ContentPolicyViolation:http://internal.amazon.com/coral/",
				wantClass: classContentFilter,
				wantCode:  "content_filter",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				run := attemptRun{
					server: &Executor{Now: func() time.Time { return now }},
					x:      &Run{},
					state:  &attemptState{classifier: upstream.Classifier{ContextWindow: true}},
				}
				resp := &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Amzn-Errortype": {tc.errorType}},
					Body:       io.NopCloser(strings.NewReader(`{"Message":"Blocked by model policy"}`)),
				}
				_, end := run.accept(attemptSent{
					config:   connectors.Config{Kind: connectors.KindBedrock},
					fact:     events.AttemptFact{StartedAt: now},
					response: resp,
				}, endpoint)
				if end == nil || end.failure == nil {
					t.Fatal("expected attempt failure")
				}
				if end.class != tc.wantClass {
					t.Fatalf("class = %q, want %q", end.class, tc.wantClass)
				}
				end.failure.class = end.class
				faultErr := end.failure.Fault()
				if faultErr.Code != tc.wantCode || faultErr.Message != "Blocked by model policy" {
					t.Fatalf("fault = %+v, want code %q message %q", faultErr, tc.wantCode, "Blocked by model policy")
				}
			})
		}
	})
}

type rejectionTestRuntime struct {
	Runtime
	installed *release.Release
	secret    []byte
}

func (rt rejectionTestRuntime) Release() *release.Release { return rt.installed }

func (rt rejectionTestRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return rt.secret, 1, nil
}

func (rejectionTestRuntime) GrantGeneration(string) int64           { return 0 }
func (rejectionTestRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (rejectionTestRuntime) RoutingInputs() *signals.Inputs         { return nil }

func newRejectionTestPin(t *testing.T, kind connectors.Kind, profile, endpoint string, secret []byte, now time.Time) (Assembly, *Pin) {
	t.Helper()
	credential := uuid.NewString()
	slot := routing.Slot{
		Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1,
		CredentialID: &credential, CredentialVersion: new(1),
	}
	provider := routing.Provider{
		Name: "test-cloud", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: kind, ProfileID: profile, ProfileRevision: connectors.ProfileRevision,
			Endpoint: endpoint, CloudRegion: "us-east-1", AuthMode: connectors.AuthStatic,
		},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: now},
		Providers:  map[string]routing.Provider{provider.ID: provider},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := &egress.Policy{
		AllowedNetworks: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		PlainHTTPHosts:  []string{"127.0.0.1"},
	}
	k := New(Options{
		Runtime: rejectionTestRuntime{installed: installed, secret: secret},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  policy,
		Now:     func() time.Time { return now },
	}, Config{MaxResponseBytes: 4096})
	target := routing.Target{
		ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "fixture-model",
		Weight: 1, Timeout: 5000, RoutingID: uuid.NewString(),
	}
	return k, &Pin{Binding: pinned.Binding{Provider: provider, Slot: slot, Model: target.ProviderModel, Target: target}}
}

func TestUnaryExchangeRejectedConnectorParsing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()

	for _, tc := range []struct {
		name           string
		cfg            connectors.Config
		status         int
		headers        http.Header
		body           string
		wantStatus     int
		wantClass      string
		wantCode       string
		wantRetryAfter time.Duration
	}{
		{
			name:           "bedrock ThrottlingException on 400 with Retry-After",
			cfg:            connectors.Config{Kind: connectors.KindBedrock},
			status:         http.StatusBadRequest,
			headers:        http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}, "Retry-After": {"9"}},
			body:           `{"message":"Throttled for unary-secret-token"}`,
			wantStatus:     http.StatusBadRequest,
			wantClass:      classRateLimit,
			wantCode:       "ThrottlingException",
			wantRetryAfter: 9 * time.Second,
		},
		{
			name:       "bedrock AccessDeniedException on 403",
			cfg:        connectors.Config{Kind: connectors.KindBedrock},
			status:     http.StatusForbidden,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:       `{"Message":"Denied for unary-secret-token"}`,
			wantStatus: http.StatusForbidden,
			wantClass:  ClassCredential,
			wantCode:   "AccessDeniedException",
		},
		{
			name:       "bedrock ValidationException on 400",
			cfg:        connectors.Config{Kind: connectors.KindBedrock},
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/"}},
			body:       `{"message":"Invalid input for unary-secret-token"}`,
			wantStatus: http.StatusBadRequest,
			wantClass:  ClassUpstreamClient,
			wantCode:   "ValidationException",
		},
		{
			name:           "bedrock 503 parses Retry-After",
			cfg:            connectors.Config{Kind: connectors.KindBedrock},
			status:         http.StatusServiceUnavailable,
			headers:        http.Header{"X-Amzn-Errortype": {"ServiceUnavailableException"}, "Retry-After": {"12"}},
			body:           `{"message":"Service busy for unary-secret-token"}`,
			wantStatus:     http.StatusServiceUnavailable,
			wantClass:      ClassUpstreamServer,
			wantCode:       "ServiceUnavailableException",
			wantRetryAfter: 12 * time.Second,
		},
		{
			name:           "anthropic 529 parses Retry-After",
			cfg:            connectors.Config{Kind: connectors.KindAnthropic},
			status:         fault.StatusOverloaded,
			headers:        http.Header{"Retry-After": {"14"}},
			body:           `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded unary-secret-token"}}`,
			wantStatus:     fault.StatusOverloaded,
			wantClass:      ClassUpstreamServer,
			wantCode:       "",
			wantRetryAfter: 14 * time.Second,
		},
		{
			name:           "sagemaker 424 unwraps 429 and Retry-After",
			cfg:            connectors.Config{Kind: connectors.KindSageMaker},
			status:         http.StatusFailedDependency,
			headers:        http.Header{"Retry-After": {"5"}},
			body:           `{"OriginalStatusCode":429,"OriginalMessage":"{\"error\":{\"type\":\"rate_limit_error\",\"code\":\"rate_limit_exceeded\",\"message\":\"Slow down unary-secret-token\"}}"}`,
			wantStatus:     http.StatusTooManyRequests,
			wantClass:      classRateLimit,
			wantCode:       "rate_limit_exceeded",
			wantRetryAfter: 5 * time.Second,
		},
		{
			name:           "sagemaker 424 unwraps 503 and Retry-After",
			cfg:            connectors.Config{Kind: connectors.KindSageMaker},
			status:         http.StatusFailedDependency,
			headers:        http.Header{"Retry-After": {"11"}},
			body:           `{"OriginalStatusCode":503,"OriginalMessage":"{\"error\":{\"type\":\"server_error\",\"code\":\"overloaded\",\"message\":\"Overloaded unary-secret-token\"}}"}`,
			wantStatus:     http.StatusServiceUnavailable,
			wantClass:      ClassUpstreamServer,
			wantCode:       "overloaded",
			wantRetryAfter: 11 * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := &Run{}
			x.Accounting.SensitiveRef().Add("unary-secret-token")
			fact := events.AttemptFact{}
			ex := &unaryExchange{
				now:   func() time.Time { return now },
				x:     x,
				state: &attemptState{classifier: upstream.Classifier{Declared: tc.cfg.Classification()}},
				bound: &boundExchange{config: tc.cfg},
				fact:  &fact,
			}
			resp := &http.Response{
				StatusCode: tc.status,
				Header:     tc.headers,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			uf := ex.rejected(resp)
			if uf == nil || uf.failure == nil || uf.failure.upstream == nil {
				t.Fatalf("unexpected unary failure: %+v", uf)
			}
			if uf.class != tc.wantClass {
				t.Fatalf("class = %q, want %q", uf.class, tc.wantClass)
			}
			if uf.failure.Status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", uf.failure.Status, tc.wantStatus)
			}
			if uf.failure.upstream.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", uf.failure.upstream.Code, tc.wantCode)
			}
			if strings.Contains(uf.failure.upstream.Message, "unary-secret-token") {
				t.Fatalf("sensitive value leaked: %q", uf.failure.upstream.Message)
			}
			if uf.failure.retryAfter != tc.wantRetryAfter {
				t.Fatalf("retryAfter = %v, want %v", uf.failure.retryAfter, tc.wantRetryAfter)
			}
		})
	}
}

func TestPinnedExchangeConnectorRejectionParsing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	awsSecret := []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456","session_token":"pinned-secret-token"}`)

	type pinnedCaller struct {
		name string
		call func(t *testing.T, k Assembly, x *Run, pin *Pin, endpoint string) *AttemptFailure
	}
	callers := []pinnedCaller{
		{
			name: "PinnedDo",
			call: func(t *testing.T, k Assembly, x *Run, pin *Pin, endpoint string) *AttemptFailure {
				_, f := k.Retained.PinnedDo(t.Context(), x, pin, http.MethodPost, endpoint, []byte(`{}`), "application/json")
				return f
			},
		},
		{
			name: "PinnedRequest",
			call: func(t *testing.T, k Assembly, x *Run, pin *Pin, endpoint string) *AttemptFailure {
				_, f := k.Retained.PinnedRequest(t.Context(), x, pin, PinnedRequestSpec{
					Method: http.MethodPost, Endpoint: endpoint, Body: strings.NewReader(`{}`), Length: 2, ContentType: "application/json", Accept: "application/json",
				})
				return f
			},
		},
		{
			name: "PinnedUpload",
			call: func(t *testing.T, k Assembly, x *Run, pin *Pin, endpoint string) *AttemptFailure {
				_, f := k.Retained.PinnedUpload(t.Context(), x, pin, endpoint, "application/json", strings.NewReader(`{}`), func() error { return nil })
				return f
			},
		},
		{
			name: "PinnedPost",
			call: func(t *testing.T, k Assembly, x *Run, pin *Pin, endpoint string) *AttemptFailure {
				_, f := k.Retained.PinnedPost(t.Context(), x, pin, endpoint, []byte(`{}`), "application/json", "application/json")
				return f
			},
		},
	}

	t.Run("bedrock X-Amzn-Errortype and redaction across all pinned helpers", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name           string
			status         int
			headers        http.Header
			body           string
			wantClass      string
			wantCode       string
			wantRetryAfter time.Duration
		}{
			{
				name:           "ThrottlingException",
				status:         http.StatusBadRequest,
				headers:        http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}, "Retry-After": {"8"}},
				body:           `{"message":"Rate limited for pinned-secret-token"}`,
				wantClass:      classRateLimit,
				wantCode:       "ThrottlingException",
				wantRetryAfter: 8 * time.Second,
			},
			{
				name:      "AccessDeniedException",
				status:    http.StatusForbidden,
				headers:   http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
				body:      `{"Message":"Forbidden for pinned-secret-token"}`,
				wantClass: ClassCredential,
				wantCode:  "AccessDeniedException",
			},
			{
				name:      "ValidationException",
				status:    http.StatusBadRequest,
				headers:   http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/"}},
				body:      `{"message":"Invalid request for pinned-secret-token"}`,
				wantClass: ClassUpstreamClient,
				wantCode:  "ValidationException",
			},
		}
		for _, caller := range callers {
			for _, tc := range cases {
				t.Run(caller.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						for k, vals := range tc.headers {
							for _, v := range vals {
								w.Header().Add(k, v)
							}
						}
						w.WriteHeader(tc.status)
						_, _ = io.WriteString(w, tc.body)
					}))
					t.Cleanup(srv.Close)
					k, pin := newRejectionTestPin(t, connectors.KindBedrock, "bedrock-invoke", srv.URL, awsSecret, now)
					x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/bedrock/test", nil), wire.BedrockInvoke, "unary")
					f := caller.call(t, k, x, pin, srv.URL+"/test")
					if f == nil || f.upstream == nil {
						t.Fatalf("expected failure with upstream error, got %+v", f)
					}
					if f.class != tc.wantClass {
						t.Fatalf("class = %q, want %q", f.class, tc.wantClass)
					}
					if f.upstream.Code != tc.wantCode {
						t.Fatalf("code = %q, want %q", f.upstream.Code, tc.wantCode)
					}
					if strings.Contains(f.upstream.Message, "pinned-secret-token") {
						t.Fatalf("sensitive value leaked: %q", f.upstream.Message)
					}
					if f.retryAfter != tc.wantRetryAfter {
						t.Fatalf("retryAfter = %v, want %v", f.retryAfter, tc.wantRetryAfter)
					}
				})
			}
		}
	})

	t.Run("doPinnedRequest parses Retry-After on HTTP 503", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Amzn-Errortype", "ServiceUnavailableException")
			w.Header().Set("Retry-After", "15")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"message":"Temporarily unavailable"}`)
		}))
		t.Cleanup(srv.Close)
		k, pin := newRejectionTestPin(t, connectors.KindBedrock, "bedrock-invoke", srv.URL, awsSecret, now)
		x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/bedrock/test", nil), wire.BedrockInvoke, "unary")
		_, f := k.Retained.PinnedDo(t.Context(), x, pin, http.MethodGet, srv.URL+"/test", nil, "")
		if f == nil || f.upstream == nil {
			t.Fatalf("expected failure, got %+v", f)
		}
		if f.class != ClassUpstreamServer {
			t.Fatalf("class = %q, want %q", f.class, ClassUpstreamServer)
		}
		if f.retryAfter != 15*time.Second {
			t.Fatalf("retryAfter = %v, want 15s", f.retryAfter)
		}
	})

	t.Run("sagemaker 424 rewrites AttemptFailure.Status on pinned path", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = io.WriteString(w, `{"OriginalStatusCode":400,"OriginalMessage":"{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"context_length_exceeded\",\"message\":\"too many tokens for pinned-secret-token\"}}"}`)
		}))
		t.Cleanup(srv.Close)
		k, pin := newRejectionTestPin(t, connectors.KindSageMaker, "sagemaker-openai-chat", srv.URL, awsSecret, now)
		x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/sagemaker/test", nil), wire.Chat, "unary")
		_, f := k.Retained.PinnedDo(t.Context(), x, pin, http.MethodPost, srv.URL+"/test", []byte(`{}`), "application/json")
		if f == nil || f.upstream == nil {
			t.Fatalf("expected failure, got %+v", f)
		}
		if f.Status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", f.Status)
		}
		if f.upstream.Code != "context_length_exceeded" {
			t.Fatalf("code = %q, want context_length_exceeded", f.upstream.Code)
		}
		if strings.Contains(f.upstream.Message, "pinned-secret-token") {
			t.Fatalf("sensitive value leaked: %q", f.upstream.Message)
		}
	})
}

func TestRealtimeDialConnectorRejectionParsing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	awsSecret := []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456","session_token":"duplex-secret-token"}`)

	for _, tc := range []struct {
		name       string
		kind       connectors.Kind
		profile    string
		status     int
		headers    http.Header
		body       string
		wantStatus int
		wantClass  string
		wantCode   string
		wantRetry  time.Duration
	}{
		{
			name:       "bedrock ThrottlingException",
			kind:       connectors.KindBedrock,
			profile:    "bedrock-invoke",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"com.amazonaws.bedrock#ThrottlingException"}, "Retry-After": {"6"}},
			body:       `{"message":"Throttled duplex-secret-token"}`,
			wantStatus: http.StatusTooManyRequests,
			wantClass:  classRateLimit,
			wantCode:   "ThrottlingException",
			wantRetry:  6 * time.Second,
		},
		{
			name:       "bedrock AccessDeniedException",
			kind:       connectors.KindBedrock,
			profile:    "bedrock-invoke",
			status:     http.StatusForbidden,
			headers:    http.Header{"X-Amzn-Errortype": {"AccessDeniedException:"}},
			body:       `{"Message":"Denied duplex-secret-token"}`,
			wantStatus: http.StatusBadGateway,
			wantClass:  ClassCredential,
			wantCode:   "upstream_permission_denied",
		},
		{
			name:       "bedrock ValidationException",
			kind:       connectors.KindBedrock,
			profile:    "bedrock-invoke",
			status:     http.StatusBadRequest,
			headers:    http.Header{"X-Amzn-Errortype": {"ValidationException:http://internal.amazon.com/coral/"}},
			body:       `{"message":"Invalid duplex-secret-token"}`,
			wantStatus: http.StatusBadRequest,
			wantClass:  ClassUpstreamClient,
			wantCode:   "ValidationException",
		},
		{
			name:       "sagemaker 424 unwraps OriginalStatusCode",
			kind:       connectors.KindSageMaker,
			profile:    "sagemaker-openai-chat",
			status:     http.StatusFailedDependency,
			body:       `{"OriginalStatusCode":400,"OriginalMessage":"{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"invalid_prompt\",\"message\":\"Bad prompt duplex-secret-token\"}}"}`,
			wantStatus: http.StatusBadRequest,
			wantClass:  ClassUpstreamClient,
			wantCode:   "invalid_prompt",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, vals := range tc.headers {
					for _, v := range vals {
						w.Header().Add(k, v)
					}
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			k, pin := newRejectionTestPin(t, tc.kind, tc.profile, srv.URL, awsSecret, now)
			x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/realtime", nil), wire.Realtime, "realtime")
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
			_, faultErr := k.Sessions.RealtimeDial(t.Context(), x, pin, wsURL)
			if faultErr == nil {
				t.Fatal("expected dial fault error")
			}
			if faultErr.Status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", faultErr.Status, tc.wantStatus)
			}
			if faultErr.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", faultErr.Code, tc.wantCode)
			}
			if strings.Contains(faultErr.Message, "duplex-secret-token") {
				t.Fatalf("sensitive value leaked: %q", faultErr.Message)
			}
			fact := x.Accounting.LastAttemptFact()
			if fact == nil || fact.Class != tc.wantClass {
				t.Fatalf("fact = %+v, want class %q", fact, tc.wantClass)
			}
			if tc.wantRetry > 0 {
				if fact.RetryAfter == nil || *fact.RetryAfter != tc.wantRetry {
					t.Fatalf("fact.RetryAfter = %v, want %v", fact.RetryAfter, tc.wantRetry)
				}
				if faultErr.RetryAfter != tc.wantRetry {
					t.Fatalf("faultErr.RetryAfter = %v, want %v", faultErr.RetryAfter, tc.wantRetry)
				}
			}
		})
	}
}

func TestStrictSessionEvidenceUsesTransportContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		family   wire.Format
		mode     string
		surface  string
		provider routing.Provider
	}{
		{wire.Realtime, "webrtc", "openai", routing.Provider{Identity: config.Identity[string]{
			Kind: "openai", ProfileID: "openai-responses", ProfileRevision: connectors.ProfileRevision,
			Endpoint: "https://api.openai.com/v1", AuthMode: "api_key",
		}}},
		{wire.NativeDuplex, "realtime", "native", routing.Provider{VendorID: "amazon-bedrock", Identity: config.Identity[string]{
			Kind: "bedrock", ProfileID: "bedrock-realtime", ProfileRevision: connectors.ProfileRevision,
			Endpoint: "https://bedrock-runtime.us-east-1.amazonaws.com", AuthMode: "static", CloudRegion: "us-east-1",
		}}},
	} {
		p := tc.provider
		p.ID, p.Enabled = "p", true
		p.Capabilities = []routing.Capability{{Model: "model-a", Operation: "realtime", Surface: tc.surface, Mode: tc.mode}}
		route := &routing.Route{Slug: "team/*", Operations: []string{"realtime"}, Fidelity: routing.RouteFidelity{Mode: routing.FidelityStrict},
			Targets: []routing.Target{{ID: "t", ProviderID: "p", ProviderModel: "model-a"}}}
		x := &Run{}
		x.Plan.historicalSnapshot = (&routing.Snapshot{Providers: map[string]routing.Provider{p.ID: p}}).ReadOnly()
		x.Identity.family = tc.family
		x.Input.SetMode(tc.mode)
		if got := strictInteractionEvidenceForRoute(x, route, routing.Attempt{TargetID: "t"}, ""); got == nil || got.PlanClass != "native_identity" {
			t.Errorf("%s/%s missing native evidence: %+v", tc.family, tc.mode, got)
		}
	}
}

func TestAttemptAcceptVendorErrorEnvelopeRejections(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	endpoint, err := url.Parse("https://upstream.example/v1/chat/completions")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name           string
		cfg            connectors.Config
		status         int
		headers        http.Header
		body           string
		wantClass      string
		wantFaultCode  string
		wantFaultMsg   string
		wantRetryAfter time.Duration
	}{
		{
			name:   "sagemaker non-424 ThrottlingException triggers rate limit and retry-after",
			cfg:    connectors.Config{Kind: connectors.KindSageMaker},
			status: http.StatusBadRequest,
			headers: http.Header{
				"X-Amzn-Errortype": {"com.amazonaws.sagemaker#ThrottlingException"},
				"Retry-After":      {"5"},
			},
			body:           `{"message":"Rate exceeded for secret-token-123"}`,
			wantClass:      classRateLimit,
			wantFaultCode:  "upstream_rate_limit",
			wantRetryAfter: 5 * time.Second,
		},
		{
			name:          "sagemaker non-424 context length code triggers context window class",
			cfg:           connectors.Config{Kind: connectors.KindSageMaker},
			status:        http.StatusBadRequest,
			headers:       http.Header{"X-Amzn-Errortype": {"ContextLengthExceeded"}},
			body:          `{"message":"Input exceeds window for secret-token-123"}`,
			wantClass:     classContextWindow,
			wantFaultCode: "upstream_rejected",
			wantFaultMsg:  "Input exceeds window for [REDACTED]",
		},
		{
			name:          "mistral typed context_length_exceeded code classifies as context window",
			cfg:           connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			status:        http.StatusBadRequest,
			body:          `{"object":"error","type":"invalid_request_error","code":"context_length_exceeded","message":"Prompt too long for secret-token-123"}`,
			wantClass:     classContextWindow,
			wantFaultCode: "upstream_rejected",
			wantFaultMsg:  "Prompt too long for [REDACTED]",
		},
		{
			name:          "mistral typed content_policy_violation classifies as content filter",
			cfg:           connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "mistral"},
			status:        http.StatusBadRequest,
			body:          `{"object":"error","type":"content_policy_violation","message":"Blocked content for secret-token-123"}`,
			wantClass:     classContentFilter,
			wantFaultCode: "content_filter",
			wantFaultMsg:  "Blocked content for [REDACTED]",
		},
		{
			name:          "cohere top-level message is parsed and redacted",
			cfg:           connectors.Config{Kind: connectors.KindOpenAICompatible, ProfileID: "cohere-v2"},
			status:        http.StatusBadRequest,
			body:          `{"id":"req-1","message":"Invalid request with secret-token-123"}`,
			wantClass:     ClassUpstreamClient,
			wantFaultCode: "upstream_rejected",
			wantFaultMsg:  "Invalid request with [REDACTED]",
		},
		{
			name:          "voyage top-level detail is parsed and redacted",
			cfg:           connectors.Config{Kind: connectors.KindOpenAICompatible, VendorID: "voyage"},
			status:        http.StatusBadRequest,
			body:          `{"detail":"Invalid model for secret-token-123"}`,
			wantClass:     ClassUpstreamClient,
			wantFaultCode: "upstream_rejected",
			wantFaultMsg:  "Invalid model for [REDACTED]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := &Run{}
			x.Accounting.SensitiveRef().Add("secret-token-123")
			run := attemptRun{
				server: &Executor{Now: func() time.Time { return now }},
				x:      x,
				state: &attemptState{classifier: upstream.Classifier{
					ContextWindow: true,
					Declared:      tc.cfg.Classification(),
				}},
			}
			resp := &http.Response{
				StatusCode: tc.status,
				Header:     tc.headers,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}
			_, end := run.accept(attemptSent{
				config:   tc.cfg,
				fact:     events.AttemptFact{StartedAt: now},
				response: resp,
			}, endpoint)
			if end == nil || end.failure == nil {
				t.Fatal("expected attempt failure")
			}
			if end.class != tc.wantClass {
				t.Fatalf("class = %q, want %q", end.class, tc.wantClass)
			}
			if end.failure.upstream == nil {
				t.Fatal("expected populated AttemptFailure.upstream")
			}
			if strings.Contains(end.failure.upstream.Message, "secret-token-123") {
				t.Fatalf("sensitive value leaked in upstream message: %q", end.failure.upstream.Message)
			}
			if tc.wantRetryAfter > 0 && end.failure.retryAfter != tc.wantRetryAfter {
				t.Fatalf("retryAfter = %v, want %v", end.failure.retryAfter, tc.wantRetryAfter)
			}
			end.failure.class = end.class
			faultErr := end.failure.Fault()
			if faultErr.Code != tc.wantFaultCode {
				t.Fatalf("fault.Code = %q, want %q", faultErr.Code, tc.wantFaultCode)
			}
			if tc.wantFaultMsg != "" && faultErr.Message != tc.wantFaultMsg {
				t.Fatalf("fault.Message = %q, want %q", faultErr.Message, tc.wantFaultMsg)
			}
		})
	}
}

func TestUpstreamErrorUnifiesAttemptFailureFault(t *testing.T) {
	t.Parallel()

	t.Run("nil failure defaults to 502", func(t *testing.T) {
		t.Parallel()
		got := UpstreamError(nil)
		if got.Status != http.StatusBadGateway || got.Code != "upstream_error" {
			t.Fatalf("UpstreamError(nil) = %+v, want 502 upstream_error", got)
		}
	})

	t.Run("rate limit preserves RetryAfter and writes header", func(t *testing.T) {
		t.Parallel()
		got := UpstreamError(&AttemptFailure{
			class:      classRateLimit,
			Status:     http.StatusTooManyRequests,
			retryAfter: 9 * time.Second,
		})
		if got.Status != http.StatusTooManyRequests || got.RetryAfter != 9*time.Second {
			t.Fatalf("UpstreamError(rate_limit) = %+v, want 429 with 9s RetryAfter", got)
		}
		rec := httptest.NewRecorder()
		fault.WriteSurfaceError(rec, got, "bedrock")
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "9" || rec.Header().Get("X-Amzn-Errortype") != "ThrottlingException" {
			t.Fatalf("WriteSurfaceError = status %d headers %v", rec.Code, rec.Header())
		}
	})

	t.Run("bodyless 503 preserves RetryAfter and maps to Bedrock ServiceUnavailableException", func(t *testing.T) {
		t.Parallel()
		failure := &AttemptFailure{
			class:      ClassUpstreamServer,
			Status:     http.StatusServiceUnavailable,
			retryAfter: 12 * time.Second,
		}
		if direct := failure.Fault(); direct.RetryAfter != 12*time.Second {
			t.Fatalf("Fault().RetryAfter = %v, want 12s", direct.RetryAfter)
		}
		got := UpstreamError(failure)
		if got.Status != http.StatusBadGateway || got.Code != "upstream_unavailable" || got.RetryAfter != 12*time.Second {
			t.Fatalf("UpstreamError(503) = %+v, want 502 upstream_unavailable RetryAfter=12s", got)
		}
		rec := httptest.NewRecorder()
		fault.WriteSurfaceError(rec, got, "bedrock")
		if rec.Header().Get("Retry-After") != "12" || rec.Header().Get("X-Amzn-Errortype") != "ServiceUnavailableException" {
			t.Fatalf("WriteSurfaceError(503) headers = %v", rec.Header())
		}
	})

	t.Run("529 overload parses Retry-After and preserves status, code, and RetryAfter across Fault and UpstreamError", func(t *testing.T) {
		t.Parallel()
		now := time.Unix(1_700_000_000, 0).UTC()
		resp := &http.Response{
			StatusCode: fault.StatusOverloaded,
			Header:     http.Header{"Retry-After": {"14"}},
			Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)),
		}
		class, failure := parseUpstreamRejection(resp, connectors.Config{Kind: connectors.KindAnthropic}, &Run{}, &attemptState{classifier: upstream.Classifier{}}, func() time.Time { return now })
		if class != ClassUpstreamServer || failure.Status != fault.StatusOverloaded || failure.retryAfter != 14*time.Second {
			t.Fatalf("parseUpstreamRejection(529) = class=%q failure=%+v, want upstream_server status=529 retryAfter=14s", class, failure)
		}

		direct := failure.Fault()
		if direct.Status != fault.StatusOverloaded || direct.Code != "upstream_overloaded" || direct.RetryAfter != 14*time.Second {
			t.Fatalf("Fault(529) = %+v, want 529 upstream_overloaded RetryAfter=14s", direct)
		}

		got := UpstreamError(failure)
		if got.Status != fault.StatusOverloaded || got.Code != "upstream_overloaded" || got.RetryAfter != 14*time.Second {
			t.Fatalf("UpstreamError(529) = %+v, want 529 upstream_overloaded RetryAfter=14s", got)
		}

		rec := httptest.NewRecorder()
		fault.WriteSurfaceError(rec, got, "anthropic")
		if rec.Code != fault.StatusOverloaded || rec.Header().Get("Retry-After") != "14" || !strings.Contains(rec.Body.String(), `"overloaded_error"`) {
			t.Fatalf("WriteSurfaceError(anthropic) = %d headers=%v body=%s", rec.Code, rec.Header(), rec.Body.String())
		}
	})

	t.Run("500 ClassUpstreamServer does not carry RetryAfter", func(t *testing.T) {
		t.Parallel()
		got := (&AttemptFailure{
			class:      ClassUpstreamServer,
			Status:     http.StatusInternalServerError,
			retryAfter: 5 * time.Second,
		}).Fault()
		if got.RetryAfter != 0 {
			t.Fatalf("500 Fault().RetryAfter = %v, want 0", got.RetryAfter)
		}
	})

	t.Run("credential 401 and 403 isolate provider auth errors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			status   int
			wantCode string
		}{
			{http.StatusUnauthorized, "upstream_authentication_failed"},
			{http.StatusForbidden, "upstream_permission_denied"},
		} {
			got := UpstreamError(&AttemptFailure{
				class:  ClassCredential,
				Status: tc.status,
				upstream: &wire.UpstreamError{
					Type:    "authentication_error",
					Code:    "AccessDeniedException",
					Message: "provider key expired",
				},
			})
			if got.Status != http.StatusBadGateway || got.Code != tc.wantCode || strings.Contains(got.Message, "provider key") {
				t.Fatalf("status %d -> %+v, want 502 %s without upstream message", tc.status, got, tc.wantCode)
			}
			rec := httptest.NewRecorder()
			fault.WriteSurfaceError(rec, got, "bedrock")
			if rec.Header().Get("X-Amzn-Errortype") != "InternalServerException" {
				t.Fatalf("status %d Bedrock header = %q, want InternalServerException", tc.status, rec.Header().Get("X-Amzn-Errortype"))
			}
		}
	})

	t.Run("timeout maps to 504 gateway_timeout and Bedrock ModelTimeoutException", func(t *testing.T) {
		t.Parallel()
		got := UpstreamError(&AttemptFailure{class: ClassTimeout})
		if got.Status != http.StatusGatewayTimeout || got.Code != "gateway_timeout" {
			t.Fatalf("UpstreamError(timeout) = %+v, want 504 gateway_timeout", got)
		}
		rec := httptest.NewRecorder()
		fault.WriteSurfaceError(rec, got, "bedrock")
		if rec.Code != http.StatusGatewayTimeout || rec.Header().Get("X-Amzn-Errortype") != "ModelTimeoutException" {
			t.Fatalf("WriteSurfaceError(timeout) = %d headers %v", rec.Code, rec.Header())
		}
	})

	t.Run("forwardable 4xx preserves safe upstream metadata and guards status 0", func(t *testing.T) {
		t.Parallel()
		got := UpstreamError(&AttemptFailure{
			class:  ClassUpstreamClient,
			Status: http.StatusUnprocessableEntity,
			upstream: &wire.UpstreamError{
				Type:    "invalid_request_error",
				Code:    "invalid_file",
				Message: "file format unsupported",
				Param:   "file",
			},
		})
		if got.Status != http.StatusUnprocessableEntity || got.Type != "invalid_request_error" || got.Code != "invalid_file" || got.Message != "file format unsupported" || got.Param == nil || *got.Param != "file" {
			t.Fatalf("UpstreamError(422) = %+v", got)
		}

		zeroClient := UpstreamError(&AttemptFailure{
			class:    ClassUpstreamClient,
			Status:   0,
			upstream: &wire.UpstreamError{Code: "bad", Message: "bad"},
		})
		if zeroClient.Status != http.StatusBadGateway {
			t.Fatalf("UpstreamError(client status 0) = %+v, want 502", zeroClient)
		}

		cancelled := UpstreamError(&AttemptFailure{class: ClassCancelled})
		if cancelled.Status != http.StatusBadGateway {
			t.Fatalf("UpstreamError(cancelled) = %+v, want non-zero 502", cancelled)
		}
	})

	t.Run("preserves canonical PascalCase Bedrock exception code and NoRetry", func(t *testing.T) {
		t.Parallel()
		got := UpstreamError(&AttemptFailure{
			class:   ClassUpstreamServer,
			Status:  http.StatusInternalServerError,
			noRetry: true,
			upstream: &wire.UpstreamError{
				Code:    "ModelErrorException",
				Message: "model invocation failed",
			},
		})
		if got.Status != http.StatusBadGateway || got.Code != "ModelErrorException" || got.Message != "model invocation failed" || !got.NoRetry {
			t.Fatalf("UpstreamError(ModelErrorException) = %+v", got)
		}
		rec := httptest.NewRecorder()
		fault.WriteSurfaceError(rec, got, "bedrock")
		if rec.Header().Get("X-Amzn-Errortype") != "ModelErrorException" || rec.Header().Get("X-Should-Retry") != "false" {
			t.Fatalf("WriteSurfaceError headers = %v", rec.Header())
		}
	})

	t.Run("forwards 402, 408, and 424 Bedrock rejections with canonical exception codes", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			status int
			code   string
			msg    string
		}{
			{http.StatusPaymentRequired, "ServiceQuotaExceededException", "quota exceeded"},
			{http.StatusRequestTimeout, "ModelTimeoutException", "model timed out"},
			{http.StatusFailedDependency, "ModelErrorException", "model failed"},
		} {
			got := UpstreamError(&AttemptFailure{
				class:    ClassUpstreamClient,
				Status:   tc.status,
				upstream: &wire.UpstreamError{Code: tc.code, Message: tc.msg},
			})
			if got.Status != tc.status || got.Code != tc.code || got.Message != tc.msg {
				t.Fatalf("UpstreamError(%d %s) = %+v", tc.status, tc.code, got)
			}
			rec := httptest.NewRecorder()
			fault.WriteSurfaceError(rec, got, "bedrock")
			if rec.Code != tc.status || rec.Header().Get("X-Amzn-Errortype") != tc.code {
				t.Fatalf("WriteSurfaceError(%d %s) = status %d headers %v", tc.status, tc.code, rec.Code, rec.Header())
			}
		}
	})
}

func TestAttemptFailureFaultForSurface(t *testing.T) {
	t.Parallel()

	t.Run("bedrock preserves canonical exception codes, statuses, Retry-After, and NoRetry", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			failure        *AttemptFailure
			wantStatus     int
			wantCode       string
			wantMessage    string
			wantErrorType  string
			wantRetryAfter string
			wantShouldRtry string
		}{
			{
				name: "424 ModelErrorException",
				failure: &AttemptFailure{
					class:    ClassUpstreamClient,
					Status:   http.StatusFailedDependency,
					upstream: &wire.UpstreamError{Code: "ModelErrorException", Message: "model failed"},
				},
				wantStatus:    http.StatusFailedDependency,
				wantCode:      "ModelErrorException",
				wantMessage:   "model failed",
				wantErrorType: "ModelErrorException",
			},
			{
				name: "408 ModelTimeoutException",
				failure: &AttemptFailure{
					class:    ClassUpstreamClient,
					Status:   http.StatusRequestTimeout,
					upstream: &wire.UpstreamError{Code: "ModelTimeoutException", Message: "timed out"},
				},
				wantStatus:    http.StatusRequestTimeout,
				wantCode:      "ModelTimeoutException",
				wantMessage:   "timed out",
				wantErrorType: "ModelTimeoutException",
			},
			{
				name: "402 ServiceQuotaExceededException",
				failure: &AttemptFailure{
					class:    ClassUpstreamClient,
					Status:   http.StatusPaymentRequired,
					upstream: &wire.UpstreamError{Code: "ServiceQuotaExceededException", Message: "quota exceeded"},
				},
				wantStatus:    http.StatusPaymentRequired,
				wantCode:      "ServiceQuotaExceededException",
				wantMessage:   "quota exceeded",
				wantErrorType: "ServiceQuotaExceededException",
			},
			{
				name: "429 ModelNotReadyException preserves Retry-After",
				failure: &AttemptFailure{
					class:      classRateLimit,
					Status:     http.StatusTooManyRequests,
					retryAfter: 5 * time.Second,
					upstream:   &wire.UpstreamError{Code: "ModelNotReadyException", Message: "model loading"},
				},
				wantStatus:     http.StatusTooManyRequests,
				wantCode:       "ModelNotReadyException",
				wantMessage:    "model loading",
				wantErrorType:  "ModelNotReadyException",
				wantRetryAfter: "5",
			},
			{
				name: "500 ModelErrorException maps to 502 and preserves NoRetry",
				failure: &AttemptFailure{
					class:    ClassUpstreamServer,
					Status:   http.StatusInternalServerError,
					noRetry:  true,
					upstream: &wire.UpstreamError{Code: "ModelErrorException", Message: "model crashed"},
				},
				wantStatus:     http.StatusBadGateway,
				wantCode:       "ModelErrorException",
				wantMessage:    "model crashed",
				wantErrorType:  "ModelErrorException",
				wantShouldRtry: "false",
			},
			{
				name: "401 credential rejection stays 502 InternalServerException",
				failure: &AttemptFailure{
					class:    ClassCredential,
					Status:   http.StatusUnauthorized,
					upstream: &wire.UpstreamError{Code: "UnrecognizedClientException", Message: "bad aws key"},
				},
				wantStatus:    http.StatusBadGateway,
				wantCode:      "upstream_authentication_failed",
				wantMessage:   "The upstream provider rejected the configured credential.",
				wantErrorType: "InternalServerException",
			},
			{
				name: "403 credential rejection stays 502 InternalServerException",
				failure: &AttemptFailure{
					class:    ClassCredential,
					Status:   http.StatusForbidden,
					upstream: &wire.UpstreamError{Code: "AccessDeniedException", Message: "denied"},
				},
				wantStatus:    http.StatusBadGateway,
				wantCode:      "upstream_permission_denied",
				wantMessage:   "The upstream provider rejected the configured credential.",
				wantErrorType: "InternalServerException",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := tc.failure.FaultForSurface("bedrock")
				if got.Status != tc.wantStatus || got.Code != tc.wantCode || got.Message != tc.wantMessage {
					t.Fatalf("FaultForSurface(bedrock) = %+v, want status=%d code=%q msg=%q", got, tc.wantStatus, tc.wantCode, tc.wantMessage)
				}
				rec := httptest.NewRecorder()
				fault.WriteSurfaceError(rec, got, "bedrock")
				if rec.Code != tc.wantStatus {
					t.Fatalf("HTTP status = %d, want %d", rec.Code, tc.wantStatus)
				}
				if hdr := rec.Header().Get("X-Amzn-Errortype"); hdr != tc.wantErrorType {
					t.Fatalf("X-Amzn-Errortype = %q, want %q", hdr, tc.wantErrorType)
				}
				if hdr := rec.Header().Get("Retry-After"); hdr != tc.wantRetryAfter {
					t.Fatalf("Retry-After = %q, want %q", hdr, tc.wantRetryAfter)
				}
				if hdr := rec.Header().Get("X-Should-Retry"); hdr != tc.wantShouldRtry {
					t.Fatalf("X-Should-Retry = %q, want %q", hdr, tc.wantShouldRtry)
				}
			})
		}
	})

	t.Run("non-Bedrock surfaces keep generic gateway fault codes", func(t *testing.T) {
		t.Parallel()
		for _, surface := range []string{"openai", "anthropic", "gemini"} {
			for _, tc := range []struct {
				name       string
				failure    *AttemptFailure
				wantStatus int
				wantCode   string
			}{
				{
					name: "424 ModelErrorException",
					failure: &AttemptFailure{
						class:    ClassUpstreamClient,
						Status:   http.StatusFailedDependency,
						upstream: &wire.UpstreamError{Code: "ModelErrorException", Message: "model failed"},
					},
					wantStatus: http.StatusFailedDependency,
					wantCode:   "upstream_rejected",
				},
				{
					name: "429 ModelNotReadyException",
					failure: &AttemptFailure{
						class:    classRateLimit,
						Status:   http.StatusTooManyRequests,
						upstream: &wire.UpstreamError{Code: "ModelNotReadyException", Message: "model loading"},
					},
					wantStatus: http.StatusTooManyRequests,
					wantCode:   "upstream_rate_limit",
				},
				{
					name: "500 ModelErrorException",
					failure: &AttemptFailure{
						class:    ClassUpstreamServer,
						Status:   http.StatusInternalServerError,
						upstream: &wire.UpstreamError{Code: "ModelErrorException", Message: "model crashed"},
					},
					wantStatus: http.StatusBadGateway,
					wantCode:   "upstream_unavailable",
				},
			} {
				got := tc.failure.FaultForSurface(surface)
				if got.Status != tc.wantStatus || got.Code != tc.wantCode {
					t.Fatalf("FaultForSurface(%q, %s) = (%d, %q), want (%d, %q)", surface, tc.name, got.Status, got.Code, tc.wantStatus, tc.wantCode)
				}
			}
		}
	})

	t.Run("gateway-originated failures are never overwritten by upstream codes", func(t *testing.T) {
		t.Parallel()
		upstreamErr := &wire.UpstreamError{Code: "ModelErrorException", Message: "upstream"}
		for _, tc := range []struct {
			name     string
			failure  *AttemptFailure
			wantCode string
		}{
			{
				name:     "gateway quota",
				failure:  &AttemptFailure{class: classRateLimit, quota: "connection", upstream: upstreamErr},
				wantCode: "rate_limit_exceeded",
			},
			{
				name:     "guardrail policy",
				failure:  &AttemptFailure{class: classPolicy, policyCode: "guardrail_blocked", upstream: upstreamErr},
				wantCode: "guardrail_blocked",
			},
			{
				name:     "contract violation",
				failure:  &AttemptFailure{class: ClassProtocol, contractCode: "invalid_provider_contract", upstream: upstreamErr},
				wantCode: "invalid_provider_contract",
			},
			{
				name:     "oversized aggregate",
				failure:  &AttemptFailure{class: ClassProtocol, aggregateTooLarge: true, upstream: upstreamErr},
				wantCode: "upstream_response_too_large",
			},
			{
				name:     "client cancelled keeps status 0",
				failure:  &AttemptFailure{class: ClassCancelled, upstream: upstreamErr},
				wantCode: "client_cancelled",
			},
		} {
			got := tc.failure.FaultForSurface("bedrock")
			if got.Code != tc.wantCode {
				t.Fatalf("%s: FaultForSurface(bedrock).Code = %q, want %q", tc.name, got.Code, tc.wantCode)
			}
		}
	})
}

func TestDuplexUpstreamErrorClassification(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	awsSecret := []byte(`{"access_key_id":"TESTBEDROCKKEY123456","secret_access_key":"TESTBEDROCKSECRET123456","session_token":"duplex-secret-token"}`)

	t.Run("RealtimeDial timeout maps to 504 gateway_timeout", func(t *testing.T) {
		t.Parallel()
		block := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-block:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(func() {
			close(block)
			srv.Close()
		})
		k, pin := newRejectionTestPin(t, connectors.KindBedrock, "bedrock-invoke", srv.URL, awsSecret, now)
		x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/realtime", nil), wire.Realtime, "realtime")
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
		_, faultErr := k.Sessions.RealtimeDial(ctx, x, pin, wsURL)
		if faultErr == nil || faultErr.Status != http.StatusGatewayTimeout || faultErr.Code != "gateway_timeout" {
			t.Fatalf("RealtimeDial timeout fault = %+v, want 504 gateway_timeout", faultErr)
		}
	})

	t.Run("BeginSessionCreate maps 401 credential and 429 retry-after via parseUpstreamRejection class", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			status     int
			headers    http.Header
			body       string
			wantStatus int
			wantCode   string
			wantRetry  time.Duration
		}{
			{
				name:       "401 credential",
				status:     http.StatusUnauthorized,
				headers:    http.Header{"X-Amzn-Errortype": {"UnrecognizedClientException"}},
				body:       `{"message":"bad key"}`,
				wantStatus: http.StatusBadGateway,
				wantCode:   "upstream_authentication_failed",
			},
			{
				name:       "429 rate limit with Retry-After",
				status:     http.StatusTooManyRequests,
				headers:    http.Header{"X-Amzn-Errortype": {"ThrottlingException"}, "Retry-After": {"5"}},
				body:       `{"message":"slow down"}`,
				wantStatus: http.StatusTooManyRequests,
				wantCode:   "ThrottlingException",
				wantRetry:  5 * time.Second,
			},
			{
				name:       "503 bodyless with Retry-After",
				status:     http.StatusServiceUnavailable,
				headers:    http.Header{"Retry-After": {"8"}},
				wantStatus: http.StatusBadGateway,
				wantCode:   "upstream_unavailable",
				wantRetry:  8 * time.Second,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					for k, vals := range tc.headers {
						for _, v := range vals {
							w.Header().Add(k, v)
						}
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				}))
				t.Cleanup(srv.Close)
				k, pin := newRejectionTestPin(t, connectors.KindBedrock, "bedrock-invoke", srv.URL, awsSecret, now)
				x := k.Entry.SessionCall(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/realtime/sessions", nil), wire.Realtime, "webrtc")
				_, faultErr := k.Sessions.BeginSessionCreate(t.Context(), t.Context(), x, pin, "webrtc", srv.URL+"/v1/realtime/sessions", "application/json", "application/json", []byte(`{}`))
				if faultErr == nil || faultErr.Status != tc.wantStatus || faultErr.Code != tc.wantCode || faultErr.RetryAfter != tc.wantRetry {
					t.Fatalf("BeginSessionCreate fault = %+v, want status=%d code=%q retry=%v", faultErr, tc.wantStatus, tc.wantCode, tc.wantRetry)
				}
			})
		}
	})
}
