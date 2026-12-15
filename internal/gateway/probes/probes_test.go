package probes

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type probeRuntime struct {
	kernel.Runtime
	rel *release.Release
}

func (r probeRuntime) Release() *release.Release { return r.rel }

type sharedHealth struct {
	scripts.Commander
	claims map[string]bool
	hashes map[string]map[string]any
}

func (s sharedHealth) Do(_ context.Context, a ...string) (any, error) {
	key := a[1]
	switch a[0] {
	case "SET":
		if s.claims[key] {
			return nil, nil
		}
		s.claims[key] = true
	case "HSET":
		if s.hashes[key] == nil {
			s.hashes[key] = map[string]any{}
		}
		s.hashes[key][a[2]] = a[3]
	case "HDEL":
		delete(s.hashes[key], a[2])
	case "HGETALL":
		return s.hashes[key], nil
	case "PEXPIRE":
	default:
		return nil, fmt.Errorf("unsupported command %s", a[0])
	}
	return "OK", nil
}

func TestProbeClaimAndRecovery(t *testing.T) {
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
			Operations:     []string{"generation"},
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
		Routes:     map[string]routing.Route{"a": route("a"), "b": route("b")},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	shared := sharedHealth{claims: map[string]bool{}, hashes: map[string]map[string]any{}}
	runner, err := scripts.NewRunner(shared, "test")
	if err != nil {
		t.Fatal(err)
	}
	state := fleet.New(runner)
	now := time.Unix(1000, 0)
	calls := 0
	p := Prober{
		Runtime:   probeRuntime{rel: rel},
		Admission: quota.NewAdmission(admission.NewDurable(runner, nil), state, nil, nil),
		Now:       func() time.Time { return now },
		Generate: func(_ context.Context, _ *release.Release, r routing.Route, req *wire.Request) kernel.ProbeAttempt {
			calls++
			if r.Slug != "a" || req.Route != r.Slug || r.MaxAttempts != 1 || r.OverallTimeout != 30000 || len(r.Targets) != 1 || r.Targets[0].ProviderID != id {
				t.Fatalf("probe route %+v request %+v", r, req)
			}
			return kernel.ProbeAttempt{Reached: true, Failed: calls == 1, Class: kernel.ClassTimeout, Latency: 7 * time.Millisecond}
		},
	}
	for i, want := range []int{1, 0, 1} {
		if i == 2 {
			clear(shared.claims)
		}
		n, err := p.probeDue(t.Context())
		if err != nil || n != want {
			t.Fatal(i, n, err)
		}
		results, err := state.Probes(t.Context())
		if err != nil || results[id].Model != "model" || results[id].LatencyMS != 7 || !results[id].ObservedAt.Equal(now) {
			t.Fatal(results, err)
		}
		circuits, err := state.Circuits(t.Context(), now)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && (results[id].Status != fleet.ProbeUnhealthy || !circuits[id].Equal(now.Add(10*time.Minute))) {
			t.Fatal(results, circuits)
		}
		if i == 2 && (calls != 2 || results[id].Status != fleet.ProbeHealthy || len(circuits) != 0) {
			t.Fatal(calls, results, circuits)
		}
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
