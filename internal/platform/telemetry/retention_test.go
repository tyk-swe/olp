package telemetry

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type retentionHarness struct {
	provider    *sdktrace.TracerProvider
	exporter    *tracetest.InMemoryExporter
	full, limit prometheus.Counter
}

func retainedTraces(t *testing.T, policy Retention) retentionHarness {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	full := prometheus.NewCounter(prometheus.CounterOpts{Name: "full"})
	limit := prometheus.NewCounter(prometheus.CounterOpts{Name: "limited"})
	queue := newBoundedSpanProcessor(exporter, full)
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(retentionSampler{sdktrace.ParentBased(sdktrace.NeverSample())}),
		sdktrace.WithSpanProcessor(newRetainingProcessor(queue, policy, limit)),
	)
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return retentionHarness{provider: provider, exporter: exporter, full: full, limit: limit}
}

func TestRetainRequestOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		duration   time.Duration
		errorClass string
		remote     bool
		sampled    bool
		want       int
	}{
		{name: "fast success"},
		{name: "slow success", duration: 2 * time.Second, want: 2},
		{name: "cancelled stream", errorClass: "client_cancelled", want: 2},
		{name: "remote opted out", remote: true, errorClass: "failure"},
		{name: "remote opted in", remote: true, sampled: true, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := retainedTraces(t, Retention{KeepErrors: true, SlowerThan: time.Second})
			ctx := t.Context()
			if tc.remote {
				sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})
				if tc.sampled {
					sc = sc.WithTraceFlags(trace.FlagsSampled)
				}
				ctx = trace.ContextWithRemoteSpanContext(ctx, sc)
			}
			tracer := tracerFrom(h.provider)
			start := time.Now()
			req, root := tracer.Start(ctx, "request", trace.WithTimestamp(start))
			_, child := tracer.Start(req, "attempt")
			if child.SpanContext().IsSampled() != tc.sampled {
				t.Fatal("upstream sampled flag changed")
			}
			child.End()
			root.SetAttributes(errorClassAttributes(tc.errorClass)...)
			root.End(trace.WithTimestamp(start.Add(tc.duration)))
			if err := h.provider.ForceFlush(ctx); err != nil {
				t.Fatal(err)
			}
			spans := h.exporter.GetSpans()
			if len(spans) != tc.want {
				t.Fatalf("exported %d spans, want %d", len(spans), tc.want)
			}
			for _, span := range spans {
				if span.Name == "attempt" && !span.Parent.Equal(root.SpanContext()) {
					t.Fatal("attempt lost its parent")
				}
			}
		})
	}
}

func TestRetainedTraceBounds(t *testing.T) {
	t.Parallel()
	h := retainedTraces(t, Retention{KeepErrors: true})
	tracer := tracerFrom(h.provider)
	ctx, root := tracer.Start(t.Context(), "request")
	for range maxHeldTraceSpans {
		_, attempt := tracer.Start(ctx, "attempt")
		attempt.End()
	}
	root.SetAttributes(attrStatus.Int(503))
	root.End()
	if err := h.provider.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := len(h.exporter.GetSpans()); got != maxHeldTraceSpans {
		t.Errorf("exported %d spans", got)
	}
	if got := testutil.ToFloat64(h.limit); got != 1 {
		t.Errorf("per-trace overflow %v", got)
	}

	roots := make([]trace.Span, exportQueueCapacity+1)
	for i := range roots {
		_, roots[i] = tracer.Start(t.Context(), "request")
	}
	for _, span := range roots {
		span.End()
	}
	if got := testutil.ToFloat64(h.full); got != 1 {
		t.Errorf("global overflow %v", got)
	}

	_, next := tracer.Start(t.Context(), "request")
	next.SetAttributes(attrStatus.Int(503))
	next.End()
	if err := h.provider.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(h.exporter.GetSpans()) != maxHeldTraceSpans+1 {
		t.Fatal("capacity not released after fast requests ended")
	}
}
