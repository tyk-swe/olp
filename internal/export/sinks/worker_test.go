package sinks

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSinksWorkerDefaults(t *testing.T) {
	t.Parallel()

	var zero Worker
	if got := zero.batchSize(); got != defaultBatchSize {
		t.Errorf("default batchSize = %d, want %d", got, defaultBatchSize)
	}
	if got := zero.concurrency(); got != defaultConcurrency {
		t.Errorf("default concurrency = %d, want %d", got, defaultConcurrency)
	}
	if got := zero.maxInFlightPerSink(); got != defaultMaxInFlightPerSink {
		t.Errorf("default maxInFlightPerSink = %d, want %d", got, defaultMaxInFlightPerSink)
	}

	custom := Worker{BatchSize: 32, Concurrency: 8, MaxInFlightPerSink: 2}
	if got := custom.batchSize(); got != 32 {
		t.Errorf("custom batchSize = %d, want 32", got)
	}
	if got := custom.concurrency(); got != 8 {
		t.Errorf("custom concurrency = %d, want 8", got)
	}
	if got := custom.maxInFlightPerSink(); got != 2 {
		t.Errorf("custom maxInFlightPerSink = %d, want 2", got)
	}
}

func TestClearCredentialsZeroesBuffers(t *testing.T) {
	t.Parallel()

	buf1 := []byte("super-secret-one")
	buf2 := []byte("super-secret-two")
	creds := map[string][]byte{"a": buf1, "b": buf2}
	clearCredentials(creds)

	if len(creds) != 0 {
		t.Fatalf("creds map not emptied: len=%d", len(creds))
	}
	for i, b := range buf1 {
		if b != 0 {
			t.Fatalf("buf1[%d] = %d, want 0", i, b)
		}
	}
	for i, b := range buf2 {
		if b != 0 {
			t.Fatalf("buf2[%d] = %d, want 0", i, b)
		}
	}
}

func TestDispatchBySinkIsolatesSlowSinkAndCapsInFlight(t *testing.T) {
	t.Parallel()

	const (
		globalCap  = 4
		perSinkCap = 2
		perSink    = 6
	)
	deliveries := make([]*delivery, 0, perSink*2)
	for i := range perSink {
		deliveries = append(deliveries,
			&delivery{id: fmt.Sprintf("slow-%d", i), sink: "slow"},
			&delivery{id: fmt.Sprintf("fast-%d", i), sink: "fast"},
		)
	}

	var (
		totalInFlight    atomic.Int64
		maxTotalInFlight atomic.Int64
		slowInFlight     atomic.Int64
		maxSlowInFlight  atomic.Int64
		fastInFlight     atomic.Int64
		maxFastInFlight  atomic.Int64
		fastDone         atomic.Int64
	)
	allFastDone := make(chan struct{})
	var closeFastOnce sync.Once
	unblockSlow := make(chan struct{})

	recordMax := func(maxVal *atomic.Int64, cur int64) {
		for {
			old := maxVal.Load()
			if cur <= old || maxVal.CompareAndSwap(old, cur) {
				return
			}
		}
	}

	resultsCh := make(chan []deliveryResult, 1)
	go func() {
		resultsCh <- dispatchBySink(t.Context(), deliveries, globalCap, perSinkCap, func(_ context.Context, d *delivery) (string, bool) {
			recordMax(&maxTotalInFlight, totalInFlight.Add(1))
			defer totalInFlight.Add(-1)

			if d.sink == "slow" {
				recordMax(&maxSlowInFlight, slowInFlight.Add(1))
				defer slowInFlight.Add(-1)
				<-unblockSlow
				return "delivery_unavailable", true
			}

			recordMax(&maxFastInFlight, fastInFlight.Add(1))
			defer fastInFlight.Add(-1)
			time.Sleep(5 * time.Millisecond)
			if fastDone.Add(1) == perSink {
				closeFastOnce.Do(func() { close(allFastDone) })
			}
			return "", true
		})
	}()

	select {
	case <-allFastDone:
	case <-time.After(2 * time.Second):
		close(unblockSlow)
		t.Fatal("healthy sink was blocked by slow sink")
	}
	close(unblockSlow)

	results := <-resultsCh
	if len(results) != len(deliveries) {
		t.Fatalf("results = %d, want %d", len(results), len(deliveries))
	}
	if got := maxTotalInFlight.Load(); got > globalCap {
		t.Errorf("max total in-flight = %d, want <= %d", got, globalCap)
	}
	if got := maxSlowInFlight.Load(); got > perSinkCap {
		t.Errorf("max slow sink in-flight = %d, want <= %d", got, perSinkCap)
	}
	if got := maxFastInFlight.Load(); got > perSinkCap {
		t.Errorf("max fast sink in-flight = %d, want <= %d", got, perSinkCap)
	}
}
