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
		features := DescribeRequest("generation", "unary", request, nil, nil)
		if text.Matches(*features) != tc.match {
			t.Errorf("%s %s: modalities %v, want text match %t", tc.family, tc.body, features.Modalities, tc.match)
		}
	}
}

func TestPredicateAttributionMatches(t *testing.T) {
	t.Parallel()

	p := Predicate{Attribution: map[string][]string{"tier": {"enterprise", "pro"}, "env": {"eu"}}}
	if !p.Static() {
		t.Fatal("attribution predicate should remain static")
	}
	if p.MatchesEveryInput() {
		t.Fatal("attribution predicate must not match every input")
	}

	for _, tc := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{"all keys match", map[string]string{"tier": "enterprise", "env": "eu", "extra": "ignored"}, true},
		{"alternate value matches", map[string]string{"tier": "pro", "env": "eu"}, true},
		{"missing one key", map[string]string{"tier": "enterprise"}, false},
		{"wrong value", map[string]string{"tier": "free", "env": "eu"}, false},
		{"nil attribution", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			features := DescribeRequest("generation", "unary", nil, nil, tc.labels)
			if got := p.Matches(*features); got != tc.want {
				t.Fatalf("Matches(%v) = %t, want %t", tc.labels, got, tc.want)
			}
		})
	}

	cloned := clonePredicate(p)
	cloned.Attribution["tier"][0] = "mutated"
	cloned.Attribution["region"] = []string{"us"}
	if p.Attribution["tier"][0] != "enterprise" || len(p.Attribution) != 2 {
		t.Fatalf("clonePredicate did not isolate attribution map: %+v", p.Attribution)
	}

	// Attribution mismatches must short-circuit before invoking classifier or plugin hooks.
	called := false
	sel := &Selector{
		ID: "enterprise_classified",
		When: Predicate{
			Attribution: map[string][]string{"tier": {"enterprise"}},
			Classifier:  &ClassifierPredicate{Route: "clf", Labels: []string{"yes"}, TimeoutMS: 1000},
		},
		Tags: []string{"premium"},
	}
	outcome := evaluateSelector(nil, sel, *DescribeRequest("generation", "unary", nil, nil, map[string]string{"tier": "free"}), Options{
		Evaluate: func(Selector) PredicateResult {
			called = true
			return PredicateResult{Matched: true}
		},
	})
	if called || outcome.Matched || outcome.Outcome != "not_matched" {
		t.Fatalf("expected attribution mismatch to skip Evaluate hook, got called=%t outcome=%+v", called, outcome)
	}
}

func TestPredicateAttributionValidation(t *testing.T) {
	t.Parallel()

	tagged := func(tag string) bool { return tag == "premium" }
	validate := func(attr map[string][]string) error {
		b := Behavior{
			Selectors: []Selector{{
				ID:   "tier",
				When: Predicate{Attribution: attr},
				Tags: []string{"premium"},
			}},
		}
		return b.Validate("chat", tagged)
	}

	if err := validate(map[string][]string{"tier": {"enterprise", "pro"}, "env": {"eu"}}); err != nil {
		t.Fatalf("valid attribution predicate failed validation: %v", err)
	}

	tooManyKeys := map[string][]string{}
	for i := range maxPredicateAttribution + 1 {
		tooManyKeys["k_"+string(rune('a'+i))] = []string{"v"}
	}
	tooManyValues := make([]string, maxPredicateList+1)
	for i := range tooManyValues {
		tooManyValues[i] = "v_" + string(rune('a'+i))
	}

	for _, tc := range []struct {
		name string
		attr map[string][]string
	}{
		{"invalid key", map[string][]string{"bad key": {"enterprise"}}},
		{"empty key", map[string][]string{"": {"enterprise"}}},
		{"empty value list", map[string][]string{"tier": {}}},
		{"duplicate values", map[string][]string{"tier": {"enterprise", "enterprise"}}},
		{"empty value", map[string][]string{"tier": {""}}},
		{"control char value", map[string][]string{"tier": {"bad\nvalue"}}},
		{"too many keys", tooManyKeys},
		{"too many values", map[string][]string{"tier": tooManyValues}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validate(tc.attr); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}
