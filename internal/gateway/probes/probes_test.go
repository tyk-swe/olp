package probes

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestProbeDeduplicationAndIsolation(t *testing.T) {
	t.Parallel()
	id := uuid.NewString()
	provider := routing.Provider{
		ID:          id,
		Name:        "test",
		RevisionID:  uuid.NewString(),
		Enabled:     true,
		HealthProbe: &routing.HealthProbe{IntervalSeconds: 600},
		Identity: config.Identity[string]{
			Kind:            "openai_compatible",
			ProfileID:       "compatible-chat",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://example.invalid/v1",
			AuthMode:        "api_key",
		},
	}
	route := func(slug string) routing.Route {
		return routing.Route{
			ID:             uuid.NewString(),
			RoutingID:      uuid.NewString(),
			Slug:           slug,
			RevisionID:     uuid.NewString(),
			Operations:     []string{"generation", "embeddings"},
			OverallTimeout: 60000,
			MaxAttempts:    4,
			Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets: []routing.Target{
				{
					ID:            uuid.NewString(),
					ProviderID:    id,
					ProviderModel: "model",
					Weight:        1,
					Timeout:       3000,
					RoutingID:     uuid.NewString(),
				},
			},
		}
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString()},
		Providers:  map[string]routing.Provider{id: provider},
		Routes:     map[string]routing.Route{"b": route("b"), "a": route("a")},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	targets := probeTargets(rel.Snapshot())
	if len(targets) != 1 || targets[0].route.Slug != "a" || targets[0].operation != "generation" {
		t.Fatalf("targets = %+v, want single generation target from route a", targets)
	}
	now := time.Unix(1000, 0)
	for _, tc := range []struct {
		name    string
		attempt kernel.ProbeAttempt
		wantOK  bool
		status  fleet.ProbeStatus
	}{
		{"timeout unhealthy", kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassTimeout, Latency: 7 * time.Millisecond}, true, fleet.ProbeUnhealthy},
		{"server unhealthy", kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassUpstreamServer, Latency: 7 * time.Millisecond}, true, fleet.ProbeUnhealthy},
		{"recovered healthy", kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 7 * time.Millisecond}, true, fleet.ProbeHealthy},
		{"unreached skipped", kernel.ProbeAttempt{Reached: false, Failed: true, Class: kernel.ClassTimeout}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := Prober{
				Now: func() time.Time { return now },
				Generate: func(_ context.Context, _ *release.Release, r routing.Route, req *wire.Request) kernel.ProbeAttempt {
					if r.Slug != "a" || req.Route != "a" || r.MaxAttempts != 1 || r.OverallTimeout != 30000 || len(r.Targets) != 1 || r.Targets[0].ProviderID != id {
						t.Fatalf("probe route %+v request %+v", r, req)
					}
					return tc.attempt
				},
			}
			got, ok := p.probe(t.Context(), rel, targets[0])
			if ok != tc.wantOK {
				t.Fatalf("probe ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && (got.Status != tc.status || got.Model != "model" || got.LatencyMS != 7 || !got.ObservedAt.Equal(now)) {
				t.Fatalf("probe result = %+v, want status %s", got, tc.status)
			}
		})
	}
}

func TestProbeEligibilityAndProviderHealth(t *testing.T) {
	t.Parallel()
	targets := probeTargets((&routing.Snapshot{
		Providers: map[string]routing.Provider{
			"p":   {ID: "p", Enabled: true, HealthProbe: &routing.HealthProbe{IntervalSeconds: 60}},
			"off": {ID: "off", Enabled: true},
		},
		Routes: map[string]routing.Route{
			"strict": {
				Slug:       "strict",
				Operations: []string{"embeddings"},
				Targets:    []routing.Target{{ProviderID: "p", ProviderModel: "strict"}},
			},
			"r": {
				Slug:           "r",
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				OverallTimeout: 2000,
				Operations:     []string{"embeddings"},
				Targets: []routing.Target{
					{ProviderID: "p", ProviderModel: "shadow", Shadow: &routing.Shadow{}},
					{ProviderID: "off"},
					{ProviderID: "p", ProviderModel: "live"},
				},
			},
		},
	}).ReadOnly())
	if len(targets) != 1 || targets[0].target.ProviderModel != "live" {
		t.Fatal(targets)
	}
	for _, reached := range []bool{false, true} {
		p := Prober{Now: time.Now, Generate: func(_ context.Context, _ *release.Release, r routing.Route, req *wire.Request) kernel.ProbeAttempt {
			if req.Family != wire.Embeddings || r.OverallTimeout != 2000 || len(r.Targets) != 1 {
				t.Fatal(req, r)
			}
			return kernel.ProbeAttempt{Reached: reached, Failed: true, Class: "rate_limited"}
		}}
		got, ok := p.probe(t.Context(), nil, targets[0])
		if ok != reached || ok && (got.Status != fleet.ProbeHealthy || got.Class != "rate_limited") {
			t.Fatal(got, ok)
		}
	}
}
