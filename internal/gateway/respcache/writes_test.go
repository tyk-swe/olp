package respcache

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

func TestBackgroundWriteOwnsResponseAndDrains(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	store, req := exactCacheRequest(t, &now)
	metrics := telemetry.NewBusinessMetrics(100, nil)
	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics)
	s := New(store).WithBackgroundWrites(nil, metrics)
	c, err := s.Initialize(&req)
	if err != nil {
		t.Fatal(err)
	}
	if failure := s.lookup(t.Context(), c, &req); failure != nil {
		t.Fatal(failure)
	}
	reply := &wire.Completion{Body: []byte("reply")}
	facts := []events.AttemptFact{{Class: events.ClassSuccess, TargetID: "t", ProviderID: "p", ProviderRevisionID: "rev", UpstreamModel: "upstream", Usage: &wire.Usage{InputTokens: 8, OutputTokens: 4}, UsageComplete: true}}
	c.CaptureFrame([]byte("frame"))
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.Now = func() time.Time {
		once.Do(func() { close(entered); <-release })
		return now
	}
	returned := make(chan struct{})
	go func() {
		s.Store(c, "generation", facts, reply, nil, 200)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("handler waited for backend")
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("write never started")
	}
	reply.Body[0] = '!'
	c.frames[0][0] = '!'
	facts[0].Usage.InputTokens = 1000
	close(release)
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A second request with exactly the same address must see the sealed reply.
	hit, failure := s.Initialize(&req)
	if failure != nil {
		t.Fatal(failure)
	}
	if failure = s.lookup(t.Context(), hit, &req); failure != nil {
		t.Fatal(failure)
	}
	if hit.entry == nil || string(hit.entry.Body) != "reply" || len(hit.entry.Frames) != 1 || string(hit.entry.Frames[0]) != "frame" || hit.metadata.Usage.InputTokens != 8 {
		t.Fatalf("mutated entry: %+v", hit.entry)
	}
	s.Store(c, "generation", facts, reply, nil, 200)
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	families, gatherErr := reg.Gather()
	if gatherErr != nil {
		t.Fatal(gatherErr)
	}
	want := map[string]float64{"olp_cache_bytes_stored_total": 10, "olp_cache_writes_dropped_total": 1}
	for _, family := range families {
		if amount, ok := want[family.GetName()]; ok && len(family.Metric) == 1 && family.Metric[0].GetCounter().GetValue() == amount {
			delete(want, family.GetName())
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing cache metrics: %v", want)
	}
}

func TestCacheWriteShutdownCancelsOutstanding(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	store, _ := exactCacheRequest(t, &now)
	s := New(store).WithBackgroundWrites(nil, nil)
	p := s.writes
	p.mu.Lock()
	p.active = maxConcurrentWrites
	p.mu.Unlock()
	p.submit(store, &State{route: "chat"}, nil)
	p.mu.Lock()
	if p.active != maxConcurrentWrites {
		t.Fatalf("saturated pool accepted %d writes", p.active)
	}
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Drain(ctx); !errors.Is(err, context.Canceled) || p.ctx.Err() == nil {
		t.Fatalf("drain: %v; worker context %v", err, p.ctx.Err())
	}
	for range maxConcurrentWrites {
		p.finish()
	}
	if err := s.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
}
