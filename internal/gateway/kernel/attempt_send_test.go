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
			wantStatus: http.StatusBadRequest,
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
			wantStatus: http.StatusForbidden,
			wantClass:  ClassCredential,
			wantCode:   "AccessDeniedException",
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
			if tc.wantRetry > 0 && (fact.RetryAfter == nil || *fact.RetryAfter != tc.wantRetry) {
				t.Fatalf("fact.RetryAfter = %v, want %v", fact.RetryAfter, tc.wantRetry)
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
