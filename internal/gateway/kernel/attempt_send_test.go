package kernel

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/upstream"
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
