package kernel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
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

func newCloudRejectionFixture(t *testing.T, kind connectors.Kind, profileID, endpoint string, now time.Time) (Assembly, *Run, *Pin) {
	t.Helper()
	credential := uuid.NewString()
	slot := routing.Slot{
		Name: "default", ID: uuid.NewString(), Enabled: true, Weight: 1,
		CredentialID: &credential, CredentialVersion: new(1),
	}
	provider := routing.Provider{
		Name: "cloud-fixture", ID: uuid.NewString(), Enabled: true, RevisionID: uuid.NewString(),
		ActiveCredential: &credential, Slots: []routing.Slot{slot},
		Identity: config.Identity[string]{
			Kind: kind, ProfileID: profileID, ProfileRevision: connectors.ProfileRevision,
			Endpoint: endpoint, AuthMode: "static", CloudRegion: "us-east-1",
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
	secret := []byte(`{"access_key_id":"AKIAFIXTUREKEY123456","secret_access_key":"FIXTURESECRETKEY1234567890","session_token":"AWS-SECRET-TOKEN"}`)
	k := New(Options{
		Runtime: rejectionTestRuntime{installed: installed, secret: secret},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  policy,
		Now:     func() time.Time { return now },
	}, Config{MaxResponseBytes: 4096})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/test", nil)
	x := k.Entry.SessionCall(w, req, wire.Bedrock, "unary")
	x.Plan.Leg.Route = &routing.Route{Slug: "test-route"}
	target := routing.Target{
		ID: uuid.NewString(), ProviderID: provider.ID, ProviderModel: "fixture-model",
		Weight: 1, Timeout: 5000, RoutingID: uuid.NewString(),
	}
	pin := &Pin{Binding: pinned.Binding{Provider: provider, Slot: slot, Model: target.ProviderModel, Target: target}}
	return k, x, pin
}

func TestUnaryExchangeRejectedConnectorParsing(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()

	t.Run("preserves Bedrock X-Amzn-Errortype codes, redacts secrets, and parses Retry-After", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			status         int
			errorType      string
			retryAfter     string
			wantClass      string
			wantCode       string
			wantRetryAfter time.Duration
		}{
			{
				name:           "ThrottlingException with Retry-After",
				status:         http.StatusTooManyRequests,
				errorType:      "com.amazonaws.bedrock#ThrottlingException",
				retryAfter:     "9",
				wantClass:      classRateLimit,
				wantCode:       "ThrottlingException",
				wantRetryAfter: 9 * time.Second,
			},
			{
				name:      "AccessDeniedException",
				status:    http.StatusForbidden,
				errorType: "AccessDeniedException:",
				wantClass: ClassCredential,
				wantCode:  "AccessDeniedException",
			},
			{
				name:      "ValidationException",
				status:    http.StatusBadRequest,
				errorType: "ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/",
				wantClass: ClassUpstreamClient,
				wantCode:  "ValidationException",
			},
			{
				name:           "HTTP 503 server error parses Retry-After",
				status:         http.StatusServiceUnavailable,
				errorType:      "ServiceUnavailableException:http://internal.amazon.com/coral/",
				retryAfter:     "12",
				wantClass:      ClassUpstreamServer,
				wantCode:       "ServiceUnavailableException",
				wantRetryAfter: 12 * time.Second,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				x := &Run{}
				x.Accounting.SensitiveRef().Add("AWS-SECRET-TOKEN")
				fact := &events.AttemptFact{}
				ex := &unaryExchange{
					now:   func() time.Time { return now },
					x:     x,
					state: &attemptState{classifier: upstream.Classifier{}},
					bound: &boundExchange{config: connectors.Config{Kind: connectors.KindBedrock}},
					fact:  fact,
				}
				hdr := http.Header{"X-Amzn-Errortype": {tc.errorType}}
				if tc.retryAfter != "" {
					hdr.Set("Retry-After", tc.retryAfter)
				}
				resp := &http.Response{
					StatusCode: tc.status,
					Header:     hdr,
					Body:       io.NopCloser(strings.NewReader(`{"message":"Rejected for AWS-SECRET-TOKEN"}`)),
				}
				got := ex.rejected(resp)
				if got == nil || got.failure == nil || got.failure.upstream == nil {
					t.Fatalf("expected unary failure with upstream error, got %+v", got)
				}
				if got.class != tc.wantClass {
					t.Fatalf("class = %q, want %q", got.class, tc.wantClass)
				}
				if got.failure.Status != tc.status {
					t.Fatalf("status = %d, want %d", got.failure.Status, tc.status)
				}
				if got.failure.upstream.Code != tc.wantCode {
					t.Fatalf("code = %q, want %q", got.failure.upstream.Code, tc.wantCode)
				}
				if strings.Contains(got.failure.upstream.Message, "AWS-SECRET-TOKEN") || !strings.Contains(got.failure.upstream.Message, "[REDACTED]") {
					t.Fatalf("message = %q, expected secret redaction", got.failure.upstream.Message)
				}
				if got.failure.retryAfter != tc.wantRetryAfter {
					t.Fatalf("retryAfter = %v, want %v", got.failure.retryAfter, tc.wantRetryAfter)
				}
			})
		}
	})

	t.Run("unwraps SageMaker HTTP 424 ModelError to OriginalStatusCode", func(t *testing.T) {
		t.Parallel()
		x := &Run{}
		x.Accounting.SensitiveRef().Add("AWS-SECRET-TOKEN")
		ex := &unaryExchange{
			now:   func() time.Time { return now },
			x:     x,
			state: &attemptState{classifier: upstream.Classifier{}},
			bound: &boundExchange{config: connectors.Config{Kind: connectors.KindSageMaker}},
			fact:  &events.AttemptFact{},
		}
		resp := &http.Response{
			StatusCode: http.StatusFailedDependency,
			Header:     http.Header{"X-Amzn-Errortype": {"ModelError"}, "Retry-After": {"6"}},
			Body:       io.NopCloser(strings.NewReader(`{"OriginalStatusCode":503,"OriginalMessage":"{\"error\":{\"type\":\"server_error\",\"code\":\"overloaded\",\"message\":\"busy for AWS-SECRET-TOKEN\"}}"}`)),
		}
		got := ex.rejected(resp)
		if got == nil || got.failure == nil || got.failure.upstream == nil {
			t.Fatalf("expected failure, got %+v", got)
		}
		if got.failure.Status != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", got.failure.Status)
		}
		if got.class != ClassUpstreamServer {
			t.Fatalf("class = %q, want %q", got.class, ClassUpstreamServer)
		}
		if got.failure.retryAfter != 6*time.Second {
			t.Fatalf("retryAfter = %v, want 6s", got.failure.retryAfter)
		}
		if strings.Contains(got.failure.upstream.Message, "AWS-SECRET-TOKEN") {
			t.Fatalf("secret leaked in message: %q", got.failure.upstream.Message)
		}
	})
}

func TestPinnedHelpersConnectorRejection(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()

	type invokeFn func(ctx context.Context, k Assembly, x *Run, pin *Pin, url string) (*PinnedResponse, *AttemptFailure)
	helpers := []struct {
		name       string
		atMostOnce bool
		call       invokeFn
	}{
		{
			name: "PinnedDo",
			call: func(ctx context.Context, k Assembly, x *Run, pin *Pin, url string) (*PinnedResponse, *AttemptFailure) {
				return k.Retained.PinnedDo(ctx, x, pin, http.MethodGet, url, nil, "")
			},
		},
		{
			name: "PinnedRequest",
			call: func(ctx context.Context, k Assembly, x *Run, pin *Pin, url string) (*PinnedResponse, *AttemptFailure) {
				return k.Retained.PinnedRequest(ctx, x, pin, PinnedRequestSpec{
					Method: http.MethodGet, Endpoint: url, Accept: "application/json",
				})
			},
		},
		{
			name:       "PinnedUpload",
			atMostOnce: true,
			call: func(ctx context.Context, k Assembly, x *Run, pin *Pin, url string) (*PinnedResponse, *AttemptFailure) {
				return k.Retained.PinnedUpload(ctx, x, pin, url, "application/json", strings.NewReader(`{"part":1}`), func() error { return nil })
			},
		},
		{
			name:       "PinnedPost",
			atMostOnce: true,
			call: func(ctx context.Context, k Assembly, x *Run, pin *Pin, url string) (*PinnedResponse, *AttemptFailure) {
				return k.Retained.PinnedPost(ctx, x, pin, url, []byte(`{"input":"hi"}`), "application/json", "application/json")
			},
		},
	}

	t.Run("Bedrock X-Amzn-Errortype and redaction across all pinned helpers", func(t *testing.T) {
		t.Parallel()
		for _, h := range helpers {
			for _, tc := range []struct {
				name           string
				status         int
				errorType      string
				retryAfter     string
				wantCode       string
				wantClass      string
				wantRetryAfter time.Duration
			}{
				{
					name:           "ThrottlingException",
					status:         http.StatusTooManyRequests,
					errorType:      "com.amazonaws.bedrock#ThrottlingException",
					retryAfter:     "8",
					wantCode:       "ThrottlingException",
					wantClass:      classRateLimit,
					wantRetryAfter: 8 * time.Second,
				},
				{
					name:      "AccessDeniedException",
					status:    http.StatusForbidden,
					errorType: "AccessDeniedException:",
					wantCode:  "AccessDeniedException",
					wantClass: ClassCredential,
				},
				{
					name:      "ValidationException",
					status:    http.StatusBadRequest,
					errorType: "ValidationException:http://internal.amazon.com/coral/com.amazon.bedrock/",
					wantCode:  "ValidationException",
					wantClass: ClassUpstreamClient,
				},
				{
					name:           "HTTP 503 Retry-After",
					status:         http.StatusServiceUnavailable,
					errorType:      "ServiceUnavailableException",
					retryAfter:     "15",
					wantCode:       "ServiceUnavailableException",
					wantClass:      ClassUpstreamServer,
					wantRetryAfter: 15 * time.Second,
				},
			} {
				t.Run(h.name+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("X-Amzn-Errortype", tc.errorType)
						if tc.retryAfter != "" {
							w.Header().Set("Retry-After", tc.retryAfter)
						}
						w.WriteHeader(tc.status)
						_, _ = io.WriteString(w, `{"message":"Denied for AWS-SECRET-TOKEN"}`)
					}))
					t.Cleanup(server.Close)

					k, x, pin := newCloudRejectionFixture(t, "bedrock", "bedrock-invoke", server.URL, now)
					_, failure := h.call(t.Context(), k, x, pin, server.URL+"/op")
					if failure == nil || failure.upstream == nil {
						t.Fatalf("expected failure with upstream error, got %+v", failure)
					}
					if failure.Status != tc.status {
						t.Fatalf("status = %d, want %d", failure.Status, tc.status)
					}
					wantClass := tc.wantClass
					wantRetryAfter := tc.wantRetryAfter
					if h.atMostOnce && tc.status == http.StatusServiceUnavailable {
						wantClass = ClassAmbiguous
						wantRetryAfter = 0
					}
					if failure.class != wantClass {
						t.Fatalf("class = %q, want %q", failure.class, wantClass)
					}
					if failure.upstream.Code != tc.wantCode {
						t.Fatalf("code = %q, want %q", failure.upstream.Code, tc.wantCode)
					}
					if strings.Contains(failure.upstream.Message, "AWS-SECRET-TOKEN") || !strings.Contains(failure.upstream.Message, "[REDACTED]") {
						t.Fatalf("message = %q, expected redaction", failure.upstream.Message)
					}
					if failure.retryAfter != wantRetryAfter {
						t.Fatalf("retryAfter = %v, want %v", failure.retryAfter, wantRetryAfter)
					}
				})
			}
		}
	})

	t.Run("SageMaker HTTP 424 ModelError unwraps OriginalStatusCode across pinned helpers", func(t *testing.T) {
		t.Parallel()
		for _, h := range helpers {
			t.Run(h.name, func(t *testing.T) {
				t.Parallel()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Amzn-Errortype", "ModelError")
					w.WriteHeader(http.StatusFailedDependency)
					_, _ = io.WriteString(w, `{"OriginalStatusCode":400,"OriginalMessage":"{\"error\":{\"type\":\"invalid_request_error\",\"code\":\"context_length_exceeded\",\"message\":\"too many tokens for AWS-SECRET-TOKEN\"}}"}`)
				}))
				t.Cleanup(server.Close)

				k, x, pin := newCloudRejectionFixture(t, connectors.KindSageMaker, "sagemaker-openai-chat", server.URL, now)
				_, failure := h.call(t.Context(), k, x, pin, server.URL+"/invocations")
				if failure == nil || failure.upstream == nil {
					t.Fatalf("expected failure with upstream error, got %+v", failure)
				}
				if failure.Status != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400", failure.Status)
				}
				if failure.upstream.Code != "context_length_exceeded" {
					t.Fatalf("code = %q, want context_length_exceeded", failure.upstream.Code)
				}
				if strings.Contains(failure.upstream.Message, "AWS-SECRET-TOKEN") {
					t.Fatalf("secret leaked in message: %q", failure.upstream.Message)
				}
			})
		}
	})
}

func TestRealtimeDialConnectorRejection(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()

	t.Run("Bedrock non-101 preserves X-Amzn-Errortype and redacts sensitive values", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			status    int
			errorType string
			wantCode  string
			wantClass string
		}{
			{
				name:      "ThrottlingException",
				status:    http.StatusTooManyRequests,
				errorType: "com.amazonaws.bedrock#ThrottlingException",
				wantCode:  "ThrottlingException",
				wantClass: classRateLimit,
			},
			{
				name:      "AccessDeniedException",
				status:    http.StatusForbidden,
				errorType: "AccessDeniedException:",
				wantCode:  "AccessDeniedException",
				wantClass: ClassCredential,
			},
			{
				name:      "ValidationException",
				status:    http.StatusBadRequest,
				errorType: "ValidationException:http://internal.amazon.com/coral/",
				wantCode:  "ValidationException",
				wantClass: ClassUpstreamClient,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Amzn-Errortype", tc.errorType)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, `{"message":"Rejected realtime dial for AWS-SECRET-TOKEN"}`)
				}))
				t.Cleanup(server.Close)

				k, x, pin := newCloudRejectionFixture(t, "bedrock", "bedrock-invoke", server.URL, now)
				wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/realtime"
				_, faultErr := k.Sessions.RealtimeDial(t.Context(), x, pin, wsURL)
				if faultErr == nil {
					t.Fatal("expected fault error")
				}
				if faultErr.Status != tc.status || faultErr.Code != tc.wantCode {
					t.Fatalf("fault = %+v, want status %d code %q", faultErr, tc.status, tc.wantCode)
				}
				if strings.Contains(faultErr.Message, "AWS-SECRET-TOKEN") || !strings.Contains(faultErr.Message, "[REDACTED]") {
					t.Fatalf("fault message = %q, expected redaction", faultErr.Message)
				}
				fact := x.Accounting.LastAttemptFact()
				if fact == nil || fact.Class != tc.wantClass {
					t.Fatalf("attempt fact = %+v, want class %q", fact, tc.wantClass)
				}
			})
		}
	})

	t.Run("SageMaker HTTP 424 ModelError rewrites status to OriginalStatusCode", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Amzn-Errortype", "ModelError")
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = io.WriteString(w, `{"OriginalStatusCode":429,"OriginalMessage":"{\"error\":{\"type\":\"rate_limit_error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow down AWS-SECRET-TOKEN\"}}"}`)
		}))
		t.Cleanup(server.Close)

		k, x, pin := newCloudRejectionFixture(t, connectors.KindSageMaker, "sagemaker-openai-chat", server.URL, now)
		wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/realtime"
		_, faultErr := k.Sessions.RealtimeDial(t.Context(), x, pin, wsURL)
		if faultErr == nil {
			t.Fatal("expected fault error")
		}
		if faultErr.Status != http.StatusTooManyRequests || faultErr.Code != "rate_limit_exceeded" {
			t.Fatalf("fault = %+v, want status 429 code rate_limit_exceeded", faultErr)
		}
		if strings.Contains(faultErr.Message, "AWS-SECRET-TOKEN") {
			t.Fatalf("secret leaked in fault message: %q", faultErr.Message)
		}
		fact := x.Accounting.LastAttemptFact()
		if fact == nil || fact.Class != classRateLimit {
			t.Fatalf("attempt fact = %+v, want class %q", fact, classRateLimit)
		}
	})
}
