package kernel

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestShadowPanicLeavesThePrimaryResponseIntact(t *testing.T) {
	h := newHarness(t, Config{MaxShadowInFlight: 1})
	var shadowCredential string
	h.republish(func(s *routing.Snapshot, _, b routing.Provider) {
		route := s.Routes[routeSlug]
		route.Targets = slices.Clone(route.Targets)
		route.Targets[1].Shadow = &routing.Shadow{SampleRate: 1}
		s.Routes[routeSlug] = route
		shadowCredential = *b.ActiveCredential
	})
	var panicked atomic.Bool
	h.rt.mu.Lock()
	h.rt.onSecret = func(id string) {
		if id == shadowCredential {
			panicked.Store(true)
			panic("credential store fault")
		}
	}
	h.rt.mu.Unlock()

	resp, body := h.chat(fullKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("primary status = %d, body = %v", resp.StatusCode, body)
	}
	if err := h.gateway.DrainShadows(t.Context()); err != nil {
		t.Fatalf("drain shadows: %v", err)
	}
	if !panicked.Load() {
		t.Fatal("the shadow never reached its credential lookup")
	}
}

func TestShadowInputUsesRouteGuardrails(t *testing.T) {
	t.Parallel()
	metrics := telemetry.NewBusinessMetrics(1000, nil)
	h := newHarness(t, Config{}, Dependencies{Business: metrics})
	h.republish(func(s *routing.Snapshot, _, _ routing.Provider) {
		route := s.Routes[routeSlug]
		route.Targets = slices.Clone(route.Targets)
		route.Targets[1].Shadow = &routing.Shadow{SampleRate: 1}
		s.Routes[routeSlug] = route
	})
	installTestGuardrail(t, h, guardrailpolicy.Input, guardrailpolicy.Redact, "builtin.pii", `{"categories":["pii.email"]}`)
	const marker = "sample@example.com"
	for slot, model := range map[string]string{"a": modelA, "b": modelB} {
		h.mock.set(slot, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || strings.Contains(string(body), marker) || !strings.Contains(string(body), "test contact") {
				t.Errorf("provider %s received unprojected input: %s, %v", slot, body, err)
			}
			completion(model, "result")(w, r)
		})
	}
	resp, body := h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"test contact `+marker+`"}]`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("primary response = %d %v", resp.StatusCode, body)
	}
	if err := h.gateway.DrainShadows(t.Context()); err != nil {
		t.Fatal(err)
	}
	if h.mock.count("a") != 1 || h.mock.count("b") != 1 {
		t.Fatalf("expected one primary and one shadow call, got %d and %d", h.mock.count("a"), h.mock.count("b"))
	}

	families := gatherBusiness(t, metrics)
	request := businessSample(t, families, "olp_request_duration_seconds", prometheus.Labels{"route": routeSlug, "outcome": "success"})
	overhead := businessSample(t, families, "olp_gateway_overhead_seconds", prometheus.Labels{"route": routeSlug})
	attempt := businessSample(t, families, "olp_attempt_duration_seconds", prometheus.Labels{"route": routeSlug, "provider_kind": "openai_compatible", "outcome_class": ClassSuccess})
	if request.GetHistogram().GetSampleCount() != 1 || overhead.GetHistogram().GetSampleCount() != 1 || attempt.GetHistogram().GetSampleCount() != 2 {
		t.Fatal("caller and shadow did not count as one request and two attempts")
	}
}
