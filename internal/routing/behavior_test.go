package routing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	pluginindex "github.com/tyk-swe/olp/internal/plugins/index"
	"github.com/tyk-swe/olp/internal/usage"
)

func TestAffinityLabelsAgreeWithRequestAttribution(t *testing.T) {
	for _, tc := range []struct {
		key   string
		valid bool
	}{
		{"team", true}, {"Team_2.name", true}, {strings.Repeat("a", 32), true},
		{"", false}, {"2team", true}, {"team/name", true}, {strings.Repeat("a", 65), false},
	} {
		t.Run(tc.key, func(t *testing.T) {
			behavior := Behavior{Affinity: &Affinity{Source: AffinityLabel, Label: tc.key}}
			routeErr := behavior.Validate("route", nil)
			labelErr := attribution.Validate(map[string]string{tc.key: "value"})
			if (routeErr == nil) != tc.valid || (labelErr == nil) != tc.valid {
				t.Errorf("valid %t, route error %v, label error %v", tc.valid, routeErr, labelErr)
			}
		})
	}
}

func TestPluginDigestAgreesAcrossIndexAndConsumers(t *testing.T) {
	hash := sha256.Sum256([]byte("example module"))
	validDigest := hex.EncodeToString(hash[:])
	for _, tc := range []struct {
		digest string
		valid  bool
	}{
		{validDigest, true}, {strings.Repeat("0", 64), true}, {strings.ToUpper(validDigest), false},
		{validDigest[:63], false}, {validDigest + "0", false}, {strings.Repeat("g", 64), false}, {"", false},
	} {
		t.Run(tc.digest, func(t *testing.T) {
			publishedAt := time.Unix(1, 0).UTC()
			index := pluginindex.Index{APIVersion: pluginindex.APIVersion, PublishedAt: publishedAt, Plugins: []pluginindex.Plugin{{
				Name: "sample", Description: "sample", Maintainer: "sample", DocumentationURL: "https://example.test/docs", Repository: "https://example.test/repo", Path: "sample",
				Releases: []pluginindex.Release{{Version: "1.0.0", Digest: tc.digest, ABIVersion: 1, SizeBytes: 1, Commit: strings.Repeat("a", 40), ReviewedAt: publishedAt, Origins: []string{"https://example.test"}, Profiles: []string{"sample"}}},
			}}}
			configuration, err := json.Marshal(guardrails.PluginSpec{ID: "sample", Version: tc.digest})
			if err != nil {
				t.Fatal(err)
			}
			_, guardrailErr := guardrails.ParseRevision(guardrails.Revision{Type: "plugin", Configuration: configuration, TimeoutMS: 1000, OnError: guardrail.FailClosed})
			behavior := Behavior{Selectors: []Selector{{ID: "selector", Route: "other", When: Predicate{Plugin: &PluginPredicate{Digest: tc.digest}}}}}
			routeErr := behavior.Validate("route", nil)
			indexErr := index.Validate()
			if (indexErr == nil) != tc.valid || (guardrailErr == nil) != tc.valid || (routeErr == nil) != tc.valid {
				t.Errorf("digest %q: valid %t, index %v, guardrail %v, route %v", tc.digest, tc.valid, indexErr, guardrailErr, routeErr)
			}
		})
	}
}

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

func TestFallbackConditionsAcceptApplicableUpstreamFailures(t *testing.T) {
	for _, tc := range []struct {
		class upstream.Class
		valid bool
	}{
		{upstream.ContextWindow, true}, {upstream.ContentFilter, true}, {upstream.RateLimit, true},
		{upstream.ServerError, false},
	} {
		t.Run(string(tc.class), func(t *testing.T) {
			behavior := Behavior{Fallbacks: []Fallback{{Route: "backup", On: []string{string(tc.class)}}}}
			if err := behavior.Validate("source", nil); (err == nil) != tc.valid {
				t.Fatalf("fallback for %q validation error = %v, valid = %t", tc.class, err, tc.valid)
			}
		})
	}
}

func TestSelectorIdentifiersAgreeWithAccounting(t *testing.T) {
	for _, tc := range []struct {
		id    string
		valid bool
	}{
		{"selector", true}, {"selector-1", true}, {"UPPER", true}, {"with_underscore", true},
		{"", false}, {strings.Repeat("a", 63), true}, {strings.Repeat("a", 64), false},
	} {
		t.Run(tc.id, func(t *testing.T) {
			behavior := Behavior{Selectors: []Selector{{ID: tc.id, Route: "destination"}}}
			behaviorErr := behavior.Validate("source", nil)
			now := time.Now().UTC()
			event := &usage.Event{
				Version: usage.WireVersion, EventID: uuid.NewString(), RequestID: uuid.NewString(),
				RuntimeGenerationID: uuid.NewString(), APIKeyID: uuid.NewString(), RouteSlug: "source",
				Operation: "generation", Surface: "openai", RequestStartedAt: now, RequestCompletedAt: now, ObservedAt: now,
				Attempts: []usage.Attempt{{
					ID: uuid.NewString(), Ordinal: 1, ProviderID: uuid.NewString(), UpstreamModel: "model",
					StartedAt: now, CompletedAt: now,
					Routing: &usage.Routing{ProviderRevisionID: uuid.NewString(), Selector: &tc.id},
				}},
			}
			payload, err := usage.Encode(event)
			if err != nil {
				t.Fatal(err)
			}
			_, accountingErr := usage.Decode(payload)
			if (behaviorErr == nil) != tc.valid || (accountingErr == nil) != tc.valid {
				t.Fatalf("routing error = %v, accounting error = %v", behaviorErr, accountingErr)
			}
		})
	}
}

func TestGatewayToolExecutionBehaviorValidatesAndRoundTrips(t *testing.T) {
	toolsetID := uuid.NewString()
	valid, err := DecodeBehavior([]byte(`{"tool_execution":"gateway","toolsets":["` + toolsetID + `"]}`))
	if err != nil || valid.IsZero() || valid.ToolExecution != "gateway" || len(valid.Toolsets) != 1 || valid.Toolsets[0] != toolsetID {
		t.Fatalf("workflow behavior was not retained: %+v, %v", valid, err)
	}
	if err := valid.Validate("route", func(string) bool { return false }); err != nil {
		t.Fatalf("valid workflow behavior refused: %v", err)
	}
	for _, tc := range []struct {
		name     string
		behavior Behavior
	}{
		{"unknown execution mode", Behavior{ToolExecution: "other"}},
		{"toolsets without gateway execution", Behavior{Toolsets: []string{toolsetID}}},
		{"malformed toolset", Behavior{ToolExecution: "gateway", Toolsets: []string{"not-a-uuid"}}},
		{"duplicate toolset", Behavior{ToolExecution: "gateway", Toolsets: []string{toolsetID, toolsetID}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.behavior.Validate("route", func(string) bool { return false }); err == nil {
				t.Fatal("invalid workflow behavior was accepted")
			}
		})
	}
}

func TestBehaviorValidationRefusesMalformedDeclarations(t *testing.T) {
	tagged := func(tag string) bool { return tag == "fast" }
	valid := Behavior{
		Fallbacks: []Fallback{{Route: "backup", On: []string{FallbackExhausted, FallbackContextWindow}}},
		Selectors: []Selector{{ID: "short", When: Predicate{MaxInputTokens: new(int64(500))}, Tags: []string{"fast"}}, {ID: "long", Route: "long-context"}},
		Retry:     Retry{"rate_limit": {MaxRetries: 2, BaseBackoffMS: 100, MaxBackoffMS: 1000, RespectRetryAfter: true}},
		Affinity:  &Affinity{Source: AffinityLabel, Label: "session"},
		Budget:    &CostLimits{DailyCostLimit: new("12.50")},
	}
	if err := valid.Validate("assistant", tagged); err != nil {
		t.Fatalf("valid behavior refused: %v", err)
	}
	if err := (CostLimits{DailyCostLimit: new("0.000000000001"), MonthlyCostLimit: new("0.000000000001")}).Validate("budget"); err != nil {
		t.Fatalf("small positive caps refused: %v", err)
	}
	for name, mutate := range map[string]func(*Behavior){
		"self fallback":      func(b *Behavior) { b.Fallbacks[0].Route = "assistant" },
		"duplicate fallback": func(b *Behavior) { b.Fallbacks = append(b.Fallbacks, b.Fallbacks[0]) },
		"unknown condition":  func(b *Behavior) { b.Fallbacks[0].On = []string{"anything"} },
		"no conditions":      func(b *Behavior) { b.Fallbacks[0].On = nil },
		"untagged selector":  func(b *Behavior) { b.Selectors[0].Tags = []string{"slow"} },
		"tags and route":     func(b *Behavior) { b.Selectors[0].Route = "backup" },
		"duplicate selector": func(b *Behavior) { b.Selectors[1].ID = "short" },
		"inverted bounds":    func(b *Behavior) { b.Selectors[0].When.MinInputTokens = new(int64(900)) },
		"unknown modality":   func(b *Behavior) { b.Selectors[0].When.Modalities = []string{"smell"} },
		"classifier self": func(b *Behavior) {
			b.Selectors[0].When.Classifier = &ClassifierPredicate{Route: "assistant", Labels: []string{"x"}, TimeoutMS: 100}
		},
		"classifier timeout": func(b *Behavior) {
			b.Selectors[0].When.Classifier = &ClassifierPredicate{Route: "tei", Labels: []string{"x"}}
		},
		"plugin identity":  func(b *Behavior) { b.Selectors[0].When.Plugin = &PluginPredicate{Digest: "not-a-digest"} },
		"credential retry": func(b *Behavior) { b.Retry["credential"] = RetryRule{MaxRetries: 1, BaseBackoffMS: 1, MaxBackoffMS: 1} },
		"retry ceiling": func(b *Behavior) {
			b.Retry["rate_limit"] = RetryRule{MaxRetries: 11, BaseBackoffMS: 1, MaxBackoffMS: 1}
		},
		"inverted backoff": func(b *Behavior) {
			b.Retry["rate_limit"] = RetryRule{MaxRetries: 1, BaseBackoffMS: 10, MaxBackoffMS: 1}
		},
		"cache key label":       func(b *Behavior) { b.Affinity = &Affinity{Source: AffinityCacheKey, Label: "session"} },
		"unlabelled affinity":   func(b *Behavior) { b.Affinity = &Affinity{Source: AffinityLabel} },
		"empty budget":          func(b *Behavior) { b.Budget = &CostLimits{} },
		"inexact budget":        func(b *Behavior) { b.Budget = &CostLimits{MonthlyCostLimit: new("1e3")} },
		"zero daily budget":     func(b *Behavior) { b.Budget = &CostLimits{DailyCostLimit: new("0")} },
		"zero monthly budget":   func(b *Behavior) { b.Budget = &CostLimits{MonthlyCostLimit: new("00.000000000000")} },
		"selector without verb": func(b *Behavior) { b.Selectors[1].Route = "" },
	} {
		t.Run(name, func(t *testing.T) {
			b := valid
			b.Fallbacks = append([]Fallback(nil), valid.Fallbacks...)
			b.Selectors = append([]Selector(nil), valid.Selectors...)
			b.Retry = Retry{}
			for class, rule := range valid.Retry {
				b.Retry[class] = rule
			}
			mutate(&b)
			if err := b.Validate("assistant", tagged); err == nil {
				t.Fatal("accepted")
			}
		})
	}
	if _, err := DecodeBehavior([]byte(`{"fallbacks":[],"surprise":1}`)); err == nil {
		t.Fatal("decoded an unknown field")
	}
	if b, err := DecodeBehavior([]byte(`{}`)); err != nil || !b.IsZero() {
		t.Fatalf("empty behavior: %+v %v", b, err)
	}
}

func TestModalitySelectorsAcceptAndMatchRequestFeatures(t *testing.T) {
	document, err := oif.ParseJSON([]byte(`{"contents":[{"role":"user","parts":[{"text":"hello"},{"inlineData":{"mimeType":"image/png","data":"YQ=="}},{"inlineData":{"mimeType":"audio/wav","data":"YQ=="}},{"inlineData":{"mimeType":"video/mp4","data":"YQ=="}},{"inlineData":{"mimeType":"application/pdf","data":"YQ=="}}]}]}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	request, err := wire.NewRequest(wire.Gemini, "route", false, document)
	if err != nil {
		t.Fatal(err)
	}
	features := DescribeRequest("generation", "unary", request, nil)
	for _, modality := range []string{"text", "image", "audio", "video", "file"} {
		t.Run(modality, func(t *testing.T) {
			predicate := Predicate{Modalities: []string{modality}}
			behavior := Behavior{Selectors: []Selector{{ID: "media", When: predicate, Route: "media-route"}}}
			if err := behavior.Validate("route", func(string) bool { return false }); err != nil {
				t.Fatalf("selector rejected: %v", err)
			}
			if !predicate.Matches(*features) {
				t.Fatalf("selector did not match request features %+v", features)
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

func TestRouteWalkKeepsDelegatedFallbacksBehindNestedServingFallbacks(t *testing.T) {
	named := Route{Slug: "named", Behavior: Behavior{Fallbacks: []Fallback{{Route: "named-backup", On: []string{FallbackRateLimit}}}}}
	serving := Route{Slug: "serving", Behavior: Behavior{Fallbacks: []Fallback{
		{Route: "ignored", On: []string{FallbackBudget}},
		{Route: "nested", On: []string{FallbackRateLimit}},
		{Route: "budget-only", On: []string{FallbackBudget}},
		{Route: "serving-backup", On: []string{FallbackRateLimit}},
	}}}
	nested := Route{Slug: "nested", Behavior: Behavior{Fallbacks: []Fallback{{Route: "nested-backup", On: []string{FallbackExhausted}}}}}
	walk := NewRouteWalk(&named).Move(&serving, true).Failed([]string{FallbackRateLimit})
	first, step, ok := walk.Next()
	if !ok || step.From != serving.Slug || step.Route != nested.Slug {
		t.Fatalf("first fallback = %+v, available %t", step, ok)
	}
	descended := first.Move(&nested, false).Failed([]string{FallbackExhausted})
	for _, want := range []struct{ from, route string }{{"nested", "nested-backup"}, {"serving", "serving-backup"}, {"named", "named-backup"}} {
		next, step, ok := descended.Next()
		if !ok || step.From != want.from || step.Route != want.route {
			t.Fatalf("fallback = %+v, available %t, want %s from %s", step, ok, want.route, want.from)
		}
		descended = next
	}
	if _, _, ok := descended.Next(); ok {
		t.Fatal("exhausted traversal offered another fallback")
	}
	if !descended.Visited(named.Slug) || !descended.Visited(serving.Slug) || !descended.Visited(nested.Slug) {
		t.Fatal("traversal forgot a visited route")
	}
	pending := first.Pending()
	if len(pending) != 2 || pending[0].Route != "serving-backup" || pending[1].Route != "named-backup" {
		t.Fatalf("remaining fallbacks = %+v", pending)
	}
	if _, step, ok := walk.Next(); !ok || step.Route != nested.Slug {
		t.Fatalf("advancing a copy changed the earlier traversal, step %+v", step)
	}
}
