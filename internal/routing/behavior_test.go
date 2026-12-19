package routing

import (
	"context"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/platform/upstream"
)

func TestRetryClassesAgreeWithUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		evidence  upstream.Evidence
		retryable bool
	}{
		{"connection", upstream.Evidence{}, true},
		{"timeout", upstream.Evidence{Interrupted: context.DeadlineExceeded}, true},
		{"rate limit", upstream.Evidence{Status: http.StatusTooManyRequests}, true},
		{"server error", upstream.Evidence{Status: http.StatusInternalServerError}, true},
		{"client error", upstream.Evidence{Status: http.StatusBadRequest}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			class := upstream.Classifier{}.Classify(tc.evidence).Class
			behavior := Behavior{Retry: Retry{string(class): {MaxRetries: 1, BaseBackoffMS: 1, MaxBackoffMS: 1}}}
			if err := behavior.Validate("source", nil); (err == nil) != tc.retryable {
				t.Fatalf("retry for %q validation error = %v, retryable = %t", class, err, tc.retryable)
			}
		})
	}
}

func TestNativeGenerationTextSelector(t *testing.T) {
	text := Predicate{Modalities: []string{"text"}}
	for _, tc := range []struct {
		family wire.Format
		body   string
		match  bool
	}{
		{wire.MistralFIM, `{"prompt":"def f():"}`, true},
		{wire.CohereChat, `{"messages":[{"role":"user","content":"hi"}]}`, true},
		{wire.CohereChat, `{"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`, true},
		{wire.CohereChat, `{"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`, false},
		{wire.CohereChat, `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"lookup","arguments":"{}"}}]}]}`, false},
	} {
		request, err := protocols.Parse(tc.family, []byte(tc.body), "code")
		if err != nil {
			t.Fatal(err)
		}
		features := DescribeRequest("generation", "unary", request, nil)
		if text.Matches(*features) != tc.match {
			t.Errorf("%s %s: modalities %v, want text match %t", tc.family, tc.body, features.Modalities, tc.match)
		}
	}
}
