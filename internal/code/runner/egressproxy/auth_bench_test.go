package egressproxy

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type slowAuthorizer struct {
	delay       time.Duration
	source      string
	runner      Runner
	stageCalls  atomic.Int64
	runnerCalls atomic.Int64
}

func (a *slowAuthorizer) StageSource(ctx context.Context, hash string) (string, error) {
	a.stageCalls.Add(1)
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return a.source, nil
}

func (a *slowAuthorizer) Runner(ctx context.Context, hash string) (Runner, error) {
	a.runnerCalls.Add(1)
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			return Runner{}, ctx.Err()
		}
	}
	return a.runner, nil
}

func BenchmarkStageAuthBurst(b *testing.B) {
	auth := &slowAuthorizer{delay: time.Millisecond, source: "npm:pkg"}
	s, err := NewServer(Config{Authorizer: auth})
	if err != nil {
		b.Fatal(err)
	}
	req := request("stage", "registry.npmjs.org:443")
	ctx := b.Context()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, ok := s.authenticate(ctx, req.Header); !ok {
				b.Error("stage authentication failed")
			}
		}
	})
	b.StopTimer()
	elapsed := b.Elapsed().Seconds()
	calls := auth.stageCalls.Load()
	b.ReportMetric(float64(calls)/float64(b.N), "db-queries/op")
	if elapsed > 0 {
		b.ReportMetric(float64(b.N)/elapsed, "auth-qps")
		b.ReportMetric(float64(calls)/elapsed, "db-qps")
	}
}

func BenchmarkRunnerAuthBurst(b *testing.B) {
	auth := &slowAuthorizer{
		delay: time.Millisecond,
		runner: Runner{
			RunnerID:   "r",
			BuildID:    "b",
			EgressMode: protocol.EgressPublicHTTPS,
		},
	}
	s, err := NewServer(Config{Authorizer: auth})
	if err != nil {
		b.Fatal(err)
	}
	req := request("runner", "public.test:443")
	ctx := b.Context()
	const burstSize = 32
	b.ResetTimer()
	for range b.N {
		s.InvalidateRunner("r")
		var wg sync.WaitGroup
		for range burstSize {
			wg.Go(func() {
				if _, ok := s.authenticate(ctx, req.Header); !ok {
					b.Error("runner authentication failed")
				}
			})
		}
		wg.Wait()
	}
	b.StopTimer()
	elapsed := b.Elapsed().Seconds()
	calls := auth.runnerCalls.Load()
	totalAuths := float64(b.N * burstSize)
	b.ReportMetric(float64(calls)/float64(b.N), "db-queries/burst")
	if elapsed > 0 {
		b.ReportMetric(totalAuths/elapsed, "auth-qps")
		b.ReportMetric(float64(calls)/elapsed, "db-qps")
	}
}
