package concurrency

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/tyk-swe/olp/internal/domain/priority"
)

func TestTransferLeavesTheSlotWithOneOwner(t *testing.T) {
	pool := NewPool(1)
	original := pool.AcquirePermit()
	moved := original.Transfer()
	original.Release()
	if pool.Admitted() != 1 || pool.AcquirePermit() != nil {
		t.Fatal("the previous owner released a transferred slot")
	}
	if original.Transfer() != nil {
		t.Error("a slot was transferred twice")
	}
	moved.Release()
	if pool.Admitted() != 0 || pool.AcquirePermit() == nil {
		t.Error("the new owner could not release the slot")
	}
}

func TestQueueSharesSlotsByClassWeight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		classes := priority.Classes()
		cycle := 0
		for _, class := range classes {
			cycle += class.Weight
		}
		pool := NewPool(1).Queue(cycle*len(classes), time.Minute)
		holder := pool.Enter()
		served := make(chan Class, cycle*len(classes))
		for class := range classes {
			for range cycle {
				permit := pool.Enter()
				go func() {
					if permit.Await(t.Context(), Class(class), time.Time{}) {
						served <- Class(class)
					}
					permit.Release()
				}()
			}
		}
		synctest.Wait()
		holder.Release()
		synctest.Wait()
		if len(served) != cap(served) {
			t.Fatalf("%d of %d waiting requests were served", len(served), cap(served))
		}
		var share [priority.Count]int
		for range cycle {
			share[<-served]++
		}
		for class, want := range classes {
			if share[class] != want.Weight {
				t.Errorf("%s requests took %d of the first %d slots, want %d", want.Name, share[class], cycle, want.Weight)
			}
		}
	})
}

func TestQueueSpanTracksOnlyBlockedWait(t *testing.T) {
	for _, result := range []string{"admitted", "cancelled", "timeout"} {
		t.Run(result, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				exporter := tracetest.NewInMemoryExporter()
				tracer := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter)).Tracer("queue")
				ctx, root := tracer.Start(t.Context(), "request")
				defer root.End()
				waiting, cancel := context.WithCancel(ctx)
				defer cancel()
				pool := NewPool(1).Queue(1, time.Minute)
				holder, waiter := pool.Enter(), pool.Enter()
				defer waiter.Release()
				if !holder.Await(ctx, Normal, time.Time{}) {
					t.Fatal("held permit refused")
				}
				completed := make(chan bool, 1)
				go func() { completed <- waiter.Await(waiting, ClassOf("high"), time.Time{}) }()
				synctest.Wait()
				switch result {
				case "admitted":
					holder.Release()
				case "cancelled":
					cancel()
				case "timeout":
					time.Sleep(time.Minute)
				}
				if <-completed != (result == "admitted") {
					t.Fatal("unexpected admission result")
				}
				spans := exporter.GetSpans()
				if len(spans) != 1 || spans[0].Name != "admission.queue" || spans[0].Parent.SpanID() != root.SpanContext().SpanID() {
					t.Fatalf("queue spans %+v", spans)
				}
				got := attribute.NewSet(spans[0].Attributes...)
				want := attribute.NewSet(attribute.String("olp.priority_class", "high"), attribute.String("olp.queue_result", result))
				if !got.Equals(&want) {
					t.Fatalf("queue attributes %v, want %v", got.ToSlice(), want.ToSlice())
				}
			})
		})
	}
}
