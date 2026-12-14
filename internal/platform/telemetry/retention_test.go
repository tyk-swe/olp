package telemetry

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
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
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
	_, sampled := tracer.Start(trace.ContextWithRemoteSpanContext(t.Context(), sc), "request")
	sampled.End()
	if err := h.provider.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if spans := h.exporter.GetSpans(); len(spans) != maxHeldTraceSpans+1 || spans[maxHeldTraceSpans].SpanContext.TraceID() != sc.TraceID() {
		t.Fatal("in-flight retention candidates prevented export of a sampled span")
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
	if len(h.exporter.GetSpans()) != maxHeldTraceSpans+2 {
		t.Fatal("capacity not released after fast requests ended")
	}
}

func TestKeepHTTPRefusalAtZeroSampleRatio(t *testing.T) {
	t.Parallel()
	exported := make(chan trace.TraceID, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("X-Source") != "test" {
			t.Error("missing OTLP environment headers")
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var batch collector.ExportTraceServiceRequest
		if err := proto.Unmarshal(data, &batch); err != nil {
			t.Error(err)
			return
		}
		for _, resource := range batch.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					if span.Name == "request" && len(span.TraceId) == 16 {
						select {
						case exported <- trace.TraceID(span.TraceId):
						default:
							t.Error("duplicate request span")
						}
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer receiver.Close()
	h, err := Install(Config{Endpoint: receiver.URL + "/v1/traces", SampleRatio: 0, Retention: Retention{KeepErrors: true}}, func(name string) (string, bool) {
		if name == "OTEL_EXPORTER_OTLP_TRACES_HEADERS" {
			return "", true
		}
		return "Authorization=Bearer%20fixture,X-Source=test", true
	})
	if err != nil {
		t.Fatal(err)
	}
	var want trace.TraceID
	h.Middleware("local")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sc := trace.SpanContextFromContext(r.Context())
		if sc.IsSampled() {
			t.Error("ratio-zero request was head sampled")
		}
		want = sc.TraceID()
		w.WriteHeader(http.StatusUnauthorized)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if err := h.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-exported:
		if got != want {
			t.Errorf("exported %s, want %s", got, want)
		}
	default:
		t.Fatal("401 trace missing at receiver")
	}
}

func TestTracePipelineMetrics(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var first sync.Once
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Do(func() {
			close(started)
			<-release
		})
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer receiver.Close()
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()

	registryFor := func(cfg Config) (*Handle, *prometheus.Registry) {
		t.Helper()
		h, err := Install(cfg, func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		registry := prometheus.NewPedanticRegistry()
		registry.MustRegister(h.Metrics())
		if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
			t.Fatalf("lint problems %v, error %v", problems, err)
		}
		t.Cleanup(func() {
			if err := h.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return h, registry
	}
	_, disabled := registryFor(Config{})
	checkTraceMetrics(t, disabled, traceMetricValues{})
	h, registry := registryFor(Config{Endpoint: receiver.URL, Retention: Retention{KeepErrors: true}})
	tracer := tracerFrom(h.provider)
	_, fast := tracer.Start(t.Context(), "request")
	fast.End()
	_, failed := tracer.Start(t.Context(), "request")
	failed.SetAttributes(attrStatus.Int(500))
	failed.End()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("export did not start")
	}
	ctx, root := tracer.Start(t.Context(), "request")
	_, attempt := tracer.Start(ctx, "attempt")
	attempt.End()
	checkTraceMetrics(t, registry, traceMetricValues{capacity: exportQueueCapacity, traces: 1, spans: 2, retained: 1, discarded: 1})
	root.SetAttributes(attrStatus.Int(500))
	root.End()
	checkTraceMetrics(t, registry, traceMetricValues{capacity: exportQueueCapacity, depth: 2, retained: 2, discarded: 1})
	resume()
	if err := h.provider.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	checkTraceMetrics(t, registry, traceMetricValues{capacity: exportQueueCapacity, retained: 2, discarded: 1, exported: 3})
}

type traceMetricValues struct {
	capacity, depth, traces, spans, retained, discarded, exported int
}

func checkTraceMetrics(t *testing.T, registry *prometheus.Registry, want traceMetricValues) {
	t.Helper()
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]float64{
		"olp_trace_export_queue_capacity":                       float64(want.capacity),
		"olp_trace_export_queue_depth":                          float64(want.depth),
		"olp_trace_exported_spans_total":                        float64(want.exported),
		"olp_trace_retention_held_traces":                       float64(want.traces),
		"olp_trace_retention_held_spans":                        float64(want.spans),
		"olp_trace_retention_decisions_total/outcome/retained":  float64(want.retained),
		"olp_trace_retention_decisions_total/outcome/discarded": float64(want.discarded),
	}
	got := make(map[string]float64)
	for _, family := range families {
		if family.GetName() == "olp_trace_export_dropped_total" {
			continue
		}
		for _, sample := range family.GetMetric() {
			name := family.GetName()
			for _, label := range sample.GetLabel() {
				name += "/" + label.GetName() + "/" + label.GetValue()
			}
			if family.GetType() == dto.MetricType_GAUGE {
				got[name] = sample.GetGauge().GetValue()
			} else {
				got[name] = sample.GetCounter().GetValue()
			}
		}
	}
	if !maps.Equal(got, expected) {
		t.Errorf("trace metrics %v, want %v", got, expected)
	}
}
