package probes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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

type staticRuntime struct {
	kernel.Runtime
	rel *release.Release
}

func (r staticRuntime) Release() *release.Release { return r.rel }

type fakeValkey struct {
	mu            sync.Mutex
	onDo          func(ctx context.Context, args []string) (any, error)
	probes        map[string]fleet.ProbeResult
	circuits      map[string]string
	cleared       map[string]bool
	inFlight      atomic.Int64
	maxInFlight   atomic.Int64
	notifyCircuit chan string
}

func newFakeValkey() *fakeValkey {
	return &fakeValkey{
		probes:        make(map[string]fleet.ProbeResult),
		circuits:      make(map[string]string),
		cleared:       make(map[string]bool),
		notifyCircuit: make(chan string, 64),
	}
}

func (f *fakeValkey) Do(ctx context.Context, args ...string) (any, error) {
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inFlight.Add(-1)

	if f.onDo != nil {
		if val, err := f.onDo(ctx, args); err != nil || val != nil {
			return val, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, nil
	}
	switch args[0] {
	case "SET":
		return "OK", nil
	case "HSET":
		if len(args) >= 4 {
			f.mu.Lock()
			switch {
			case strings.HasSuffix(args[1], ":health:probes"):
				var res fleet.ProbeResult
				if err := json.Unmarshal([]byte(args[3]), &res); err == nil {
					f.probes[args[2]] = res
				}
			case strings.HasSuffix(args[1], ":health:circuits"):
				f.circuits[args[2]] = args[3]
				delete(f.cleared, args[2])
			}
			f.mu.Unlock()
			if strings.HasSuffix(args[1], ":health:circuits") {
				select {
				case f.notifyCircuit <- args[2]:
				default:
				}
			}
		}
		return int64(1), nil
	case "HDEL":
		if len(args) >= 3 && strings.HasSuffix(args[1], ":health:circuits") {
			f.mu.Lock()
			delete(f.circuits, args[2])
			f.cleared[args[2]] = true
			f.mu.Unlock()
			select {
			case f.notifyCircuit <- args[2]:
			default:
			}
		}
		return int64(1), nil
	case "PEXPIRE":
		return int64(1), nil
	default:
		return nil, nil
	}
}

func (f *fakeValkey) Pipeline(_ context.Context, _ ...[]string) ([]any, error) {
	return nil, nil
}

func newTestAdmission(tb testing.TB, cmd scripts.Commander) *quota.Admission {
	tb.Helper()
	runner, err := scripts.NewRunner(cmd, "test")
	if err != nil {
		tb.Fatal(err)
	}
	return quota.NewAdmission(&admission.Limiter{}, fleet.New(runner), nil, nil)
}

func newMultiProviderRelease(tb testing.TB, names []string) (*release.Release, map[string]string) {
	tb.Helper()
	providers := make(map[string]routing.Provider, len(names))
	targets := make([]routing.Target, 0, len(names))
	ids := make(map[string]string, len(names))
	for i, name := range names {
		id := uuid.NewString()
		ids[name] = id
		providers[id] = routing.Provider{
			ID:          id,
			Name:        name,
			RevisionID:  uuid.NewString(),
			Enabled:     true,
			HealthProbe: &routing.HealthProbe{IntervalSeconds: 60},
			Identity: config.Identity[string]{
				Kind:            "openai_compatible",
				ProfileID:       "compatible-chat",
				ProfileRevision: connectors.ProfileRevision,
				Endpoint:        "https://example.invalid/v1",
				AuthMode:        "api_key",
			},
		}
		targets = append(targets, routing.Target{
			ID:            uuid.NewString(),
			ProviderID:    id,
			ProviderModel: fmt.Sprintf("model-%d", i),
			Weight:        1,
			Timeout:       3000,
			RoutingID:     uuid.NewString(),
		})
	}
	rel, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString()},
		Providers:  providers,
		Routes: map[string]routing.Route{
			"route-a": {
				ID:             uuid.NewString(),
				RoutingID:      uuid.NewString(),
				Slug:           "route-a",
				RevisionID:     uuid.NewString(),
				Operations:     []string{"generation"},
				OverallTimeout: 60000,
				MaxAttempts:    4,
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets:        targets,
			},
		},
	}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return rel, ids
}

func TestProbeDueConcurrentWithoutHeadOfLineBlocking(t *testing.T) {
	t.Parallel()
	rel, ids := newMultiProviderRelease(t, []string{"slow", "healthy1", "unhealthy", "healthy2"})
	valkey := newFakeValkey()
	now := time.Unix(2000, 0).UTC()

	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})

	p := Prober{
		Now:         func() time.Time { return now },
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: 4,
		Generate: func(ctx context.Context, _ *release.Release, r routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			pid := r.Targets[0].ProviderID
			if pid == ids["slow"] {
				close(slowStarted)
				select {
				case <-releaseSlow:
				case <-ctx.Done():
					return kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassTimeout}
				}
				return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 20 * time.Millisecond}
			}
			if pid == ids["unhealthy"] {
				return kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassUpstreamServer, Latency: 5 * time.Millisecond}
			}
			return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 5 * time.Millisecond}
		},
	}

	type passResult struct {
		probed int
		err    error
	}
	done := make(chan passResult, 1)
	go func() {
		probed, err := p.probeDue(t.Context())
		done <- passResult{probed: probed, err: err}
	}()

	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow target to start")
	}

	// All fast targets must publish their probe results and circuits to Valkey
	// while slow is still blocked. If probes serialize, this will time out.
	publishedFast := map[string]bool{}
	waitDeadline := time.After(2 * time.Second)
	for len(publishedFast) < 3 {
		select {
		case pid := <-valkey.notifyCircuit:
			if pid != ids["slow"] {
				publishedFast[pid] = true
			}
		case <-waitDeadline:
			close(releaseSlow)
			t.Fatalf("fast targets blocked behind slow; only published %v", publishedFast)
		}
	}

	valkey.mu.Lock()
	if got := valkey.probes[ids["healthy1"]].Status; got != fleet.ProbeHealthy || !valkey.cleared[ids["healthy1"]] {
		valkey.mu.Unlock()
		close(releaseSlow)
		t.Fatalf("healthy1 not published healthy and cleared: probe=%+v cleared=%v", valkey.probes[ids["healthy1"]], valkey.cleared[ids["healthy1"]])
	}
	if got := valkey.probes[ids["unhealthy"]].Status; got != fleet.ProbeUnhealthy || valkey.circuits[ids["unhealthy"]] == "" {
		valkey.mu.Unlock()
		close(releaseSlow)
		t.Fatalf("unhealthy not published unhealthy with open circuit: probe=%+v circuit=%q", valkey.probes[ids["unhealthy"]], valkey.circuits[ids["unhealthy"]])
	}
	if got := valkey.probes[ids["healthy2"]].Status; got != fleet.ProbeHealthy || !valkey.cleared[ids["healthy2"]] {
		valkey.mu.Unlock()
		close(releaseSlow)
		t.Fatalf("healthy2 not published healthy and cleared: probe=%+v cleared=%v", valkey.probes[ids["healthy2"]], valkey.cleared[ids["healthy2"]])
	}
	valkey.mu.Unlock()

	close(releaseSlow)
	res := <-done
	if res.err != nil {
		t.Fatalf("probeDue error = %v, want nil", res.err)
	}
	if res.probed != 4 {
		t.Fatalf("probed = %d, want 4", res.probed)
	}
}

func TestProbeDueWallClockSpeedup(t *testing.T) {
	t.Parallel()
	const (
		numTargets   = 4
		probeLatency = 60 * time.Millisecond
	)
	names := make([]string, numTargets)
	for i := range numTargets {
		names[i] = fmt.Sprintf("p%d", i)
	}
	rel, _ := newMultiProviderRelease(t, names)
	valkey := newFakeValkey()

	p := Prober{
		Now:         time.Now,
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: numTargets,
		Generate: func(_ context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			time.Sleep(probeLatency)
			return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: probeLatency}
		},
	}

	start := time.Now()
	probed, err := p.probeDue(t.Context())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("probeDue error = %v", err)
	}
	if probed != numTargets {
		t.Fatalf("probed = %d, want %d", probed, numTargets)
	}
	// Sequential execution takes at least numTargets*probeLatency (240ms).
	sequentialMin := time.Duration(numTargets) * probeLatency
	if elapsed >= sequentialMin {
		t.Fatalf("probeDue took %v, expected faster than sequential minimum %v", elapsed, sequentialMin)
	}
}

func TestProbeDueBoundedConcurrency(t *testing.T) {
	t.Parallel()
	const (
		numTargets = 6
		capWorkers = 2
	)
	names := make([]string, numTargets)
	for i := range numTargets {
		names[i] = fmt.Sprintf("p%d", i)
	}
	rel, _ := newMultiProviderRelease(t, names)
	valkey := newFakeValkey()

	var inFlight, maxInFlight atomic.Int64
	p := Prober{
		Now:         time.Now,
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: capWorkers,
		Generate: func(_ context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inFlight.Add(-1)
			return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 25 * time.Millisecond}
		},
	}

	probed, err := p.probeDue(t.Context())
	if err != nil {
		t.Fatalf("probeDue error = %v", err)
	}
	if probed != numTargets {
		t.Fatalf("probed = %d, want %d", probed, numTargets)
	}
	if got := maxInFlight.Load(); got > capWorkers {
		t.Fatalf("max concurrent probes = %d, exceeds pool cap %d", got, capWorkers)
	}
	if got := maxInFlight.Load(); got < capWorkers {
		t.Fatalf("max concurrent probes = %d, expected pool to utilize concurrency %d", got, capWorkers)
	}
	if got := valkey.maxInFlight.Load(); got > capWorkers {
		t.Fatalf("max concurrent Valkey calls = %d, exceeds pool cap %d", got, capWorkers)
	}
}

func TestProbeDuePerTargetDeadline(t *testing.T) {
	t.Parallel()
	rel, ids := newMultiProviderRelease(t, []string{"hang", "fast"})
	valkey := newFakeValkey()

	// First check default probeDeadline is applied to Generate's context.
	var defaultRemaining time.Duration
	defaultProber := Prober{
		Now:       time.Now,
		Runtime:   staticRuntime{rel: rel},
		Admission: newTestAdmission(t, newFakeValkey()),
		Generate: func(ctx context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Error("expected probe context to have a deadline")
			} else {
				defaultRemaining = time.Until(deadline)
			}
			return kernel.ProbeAttempt{Reached: true}
		},
	}
	if _, ok := defaultProber.probe(t.Context(), rel, probeTargets(rel.Snapshot())[0]); !ok {
		t.Fatal("expected default probe to succeed")
	}
	if defaultRemaining <= 0 || defaultRemaining > probeDeadline {
		t.Fatalf("default probe deadline remaining = %v, want (0, %v]", defaultRemaining, probeDeadline)
	}

	// Now verify a stalled target hits its per-target deadline while a fast
	// sibling succeeds, and the timed-out target still publishes ProbeUnhealthy
	// and opens its circuit using the non-expired parent context.
	now := time.Unix(3000, 0).UTC()
	p := Prober{
		Now:         func() time.Time { return now },
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: 2,
		deadline:    40 * time.Millisecond,
		Generate: func(ctx context.Context, _ *release.Release, r routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			if r.Targets[0].ProviderID == ids["hang"] {
				<-ctx.Done()
				return kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassTimeout, Latency: 40 * time.Millisecond}
			}
			return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 2 * time.Millisecond}
		},
	}

	probed, err := p.probeDue(t.Context())
	if err != nil {
		t.Fatalf("probeDue error = %v", err)
	}
	if probed != 2 {
		t.Fatalf("probed = %d, want 2", probed)
	}
	valkey.mu.Lock()
	defer valkey.mu.Unlock()
	if got := valkey.probes[ids["hang"]].Status; got != fleet.ProbeUnhealthy || valkey.circuits[ids["hang"]] == "" {
		t.Fatalf("hang expected unhealthy with open circuit, got probe=%+v circuit=%q", valkey.probes[ids["hang"]], valkey.circuits[ids["hang"]])
	}
	if got := valkey.probes[ids["fast"]].Status; got != fleet.ProbeHealthy || !valkey.cleared[ids["fast"]] {
		t.Fatalf("fast expected healthy with cleared circuit, got probe=%+v cleared=%v", valkey.probes[ids["fast"]], valkey.cleared[ids["fast"]])
	}
}

func TestProbeDueValkeyErrorIsolationAndAggregation(t *testing.T) {
	t.Parallel()
	rel, ids := newMultiProviderRelease(t, []string{"claim-err", "record-err", "circuit-err", "ok"})
	valkey := newFakeValkey()

	errClaim := errors.New("claim failed")
	errRecord := errors.New("record failed")
	errCircuit := errors.New("circuit failed")

	valkey.onDo = func(_ context.Context, args []string) (any, error) {
		if len(args) >= 2 && args[0] == "SET" && strings.Contains(args[1], ids["claim-err"]) {
			return nil, errClaim
		}
		if len(args) >= 3 && args[0] == "HSET" && strings.HasSuffix(args[1], ":health:probes") && args[2] == ids["record-err"] {
			return nil, errRecord
		}
		if len(args) >= 3 && args[0] == "HDEL" && strings.HasSuffix(args[1], ":health:circuits") && args[2] == ids["circuit-err"] {
			return nil, errCircuit
		}
		return nil, nil
	}

	var probedProviders sync.Map
	p := Prober{
		Now:         time.Now,
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: 4,
		Generate: func(_ context.Context, _ *release.Release, r routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			probedProviders.Store(r.Targets[0].ProviderID, true)
			return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: 3 * time.Millisecond}
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		checkpointCalls int
		checkpointCount int
		checkpointErr   error
	)
	p.Run(ctx, func(_ context.Context, probed int, err error) {
		checkpointCalls++
		checkpointCount = probed
		checkpointErr = err
		cancel()
	})

	if checkpointCalls != 1 {
		t.Fatalf("checkpoint calls = %d, want 1", checkpointCalls)
	}
	if checkpointCount != 3 {
		t.Fatalf("checkpoint probed = %d, want 3", checkpointCount)
	}
	for _, want := range []error{errClaim, errRecord, errCircuit} {
		if !errors.Is(checkpointErr, want) {
			t.Fatalf("checkpoint err = %v, want joined error containing %v", checkpointErr, want)
		}
	}
	if _, ok := probedProviders.Load(ids["ok"]); !ok {
		t.Fatal("unrelated provider ok was not probed")
	}
	valkey.mu.Lock()
	defer valkey.mu.Unlock()
	if got := valkey.probes[ids["ok"]].Status; got != fleet.ProbeHealthy || !valkey.cleared[ids["ok"]] {
		t.Fatalf("ok expected healthy and cleared, got probe=%+v cleared=%v", valkey.probes[ids["ok"]], valkey.cleared[ids["ok"]])
	}
}

func TestProberRunCancellationStopsWorkers(t *testing.T) {
	t.Parallel()
	rel, _ := newMultiProviderRelease(t, []string{"p0", "p1", "p2", "p3"})
	valkey := newFakeValkey()

	var activeWorkers atomic.Int64
	started := make(chan struct{}, 4)

	p := Prober{
		Now:         time.Now,
		Runtime:     staticRuntime{rel: rel},
		Admission:   newTestAdmission(t, valkey),
		Concurrency: 2,
		Generate: func(ctx context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			activeWorkers.Add(1)
			defer activeWorkers.Add(-1)
			started <- struct{}{}
			<-ctx.Done()
			return kernel.ProbeAttempt{}
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	var checkpointCalled atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx, func(_ context.Context, _ int, _ error) {
			checkpointCalled.Store(true)
		})
	}()

	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("timed out waiting for probe workers to start")
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Prober.Run did not return promptly after context cancellation")
	}

	if got := activeWorkers.Load(); got != 0 {
		t.Fatalf("activeWorkers after shutdown = %d, want 0", got)
	}
	if checkpointCalled.Load() {
		t.Fatal("checkpoint should not be called after parent context cancellation")
	}
}

func TestShareProbeUsesProviderEffectiveCircuitOpenDuration(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	valkey := newFakeValkey()
	providerID := uuid.NewString()
	rel, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString()},
		Providers: map[string]routing.Provider{
			providerID: {
				ID:          providerID,
				Name:        "flaky",
				RevisionID:  uuid.NewString(),
				Enabled:     true,
				HealthProbe: &routing.HealthProbe{IntervalSeconds: 60},
				HealthPolicy: &routing.HealthPolicyOverride{
					CircuitOpenSeconds: new(int64(180)),
				},
				Identity: config.Identity[string]{
					Kind:            "openai_compatible",
					ProfileID:       "compatible-chat",
					ProfileRevision: connectors.ProfileRevision,
					Endpoint:        "https://example.invalid/v1",
					AuthMode:        "api_key",
				},
			},
		},
		Routes: map[string]routing.Route{
			"route-a": {
				ID:             uuid.NewString(),
				RoutingID:      uuid.NewString(),
				Slug:           "route-a",
				RevisionID:     uuid.NewString(),
				Operations:     []string{"generation"},
				OverallTimeout: 60000,
				MaxAttempts:    2,
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{
					ID:            uuid.NewString(),
					ProviderID:    providerID,
					ProviderModel: "model-1",
					Weight:        1,
					Timeout:       3000,
					RoutingID:     uuid.NewString(),
				}},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	p := Prober{
		Now:       func() time.Time { return now },
		Runtime:   staticRuntime{rel: rel},
		Admission: newTestAdmission(t, valkey),
		Generate: func(_ context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
			return kernel.ProbeAttempt{Reached: true, Failed: true, Class: kernel.ClassUpstreamServer}
		},
	}

	probed, err := p.probeDue(t.Context())
	if err != nil {
		t.Fatalf("probeDue failed: %v", err)
	}
	if probed != 1 {
		t.Fatalf("probed = %d, want 1", probed)
	}
	wantUntil := fmt.Sprintf("%d", now.Add(180*time.Second).UnixMilli())
	valkey.mu.Lock()
	gotUntil := valkey.circuits[providerID]
	valkey.mu.Unlock()
	if gotUntil != wantUntil {
		t.Fatalf("published circuit until = %q, want %q (180s override)", gotUntil, wantUntil)
	}
}

func BenchmarkProbeDue(b *testing.B) {
	const (
		numTargets   = 8
		probeLatency = 2 * time.Millisecond
	)
	names := make([]string, numTargets)
	for i := range numTargets {
		names[i] = fmt.Sprintf("bench-p%d", i)
	}
	rel, _ := newMultiProviderRelease(b, names)

	for _, concurrency := range []int{1, 8} {
		b.Run(fmt.Sprintf("Concurrency=%d", concurrency), func(b *testing.B) {
			valkey := newFakeValkey()
			p := Prober{
				Now:         time.Now,
				Runtime:     staticRuntime{rel: rel},
				Admission:   newTestAdmission(b, valkey),
				Concurrency: concurrency,
				Generate: func(_ context.Context, _ *release.Release, _ routing.Route, _ *wire.Request) kernel.ProbeAttempt {
					time.Sleep(probeLatency)
					return kernel.ProbeAttempt{Reached: true, Failed: false, Latency: probeLatency}
				},
			}
			b.ResetTimer()
			for b.Loop() {
				probed, err := p.probeDue(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				if probed != numTargets {
					b.Fatalf("probed = %d, want %d", probed, numTargets)
				}
			}
		})
	}
}
