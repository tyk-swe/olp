package telemetry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type closingExporter struct {
	err error
}

func (closingExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (e closingExporter) Shutdown(context.Context) error                           { return e.err }

type delayedShutdownContext struct {
	context.Context
	workerDone <-chan struct{}
	firstCheck bool
}

func (ctx *delayedShutdownContext) Done() <-chan struct{} {
	if ctx.firstCheck {
		select {
		case <-ctx.workerDone:
		case <-ctx.Context.Done():
		}
	}
	ctx.firstCheck = true
	return ctx.Context.Done()
}

func TestTraceShutdownReturnsExporterResultAfterWorkerExit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), exportTimeout)
	defer cancel()
	exporterError := errors.New("collector shutdown failed")
	for _, want := range []error{nil, exporterError} {
		for range 16 {
			processor := newBoundedSpanProcessor(closingExporter{err: want}, nil)
			delayed := &delayedShutdownContext{Context: ctx, workerDone: processor.done}
			if got := processor.Shutdown(delayed); !errors.Is(got, want) {
				t.Fatalf("trace shutdown returned %v, want %v", got, want)
			}
		}
	}
}

func TestBusinessMetricsExposeLintCleanFamilies(t *testing.T) {
	tenants, err := ParseMetricsTenantLabels("end_user,PROJECT,key,project,")
	if err != nil {
		t.Fatal(err)
	}
	metrics := NewBusinessMetrics(1000, tenants)
	labels := BusinessLabels{Route: "chat", ProviderKind: "openai_compatible", Project: "p", Key: "k", EndUser: "u"}
	input, output := int64(4), int64(6)
	metrics.Tokens(labels, &input, &output)
	metrics.Cost(labels, "USD", 0.25)
	metrics.FirstToken(labels, 0.2, trace.SpanContext{})
	metrics.OutputRate(labels, 6, 0.5)
	metrics.Guardrail(labels, "input", "block", "matched", 12)
	metrics.Cache("chat", "miss", 128, true)
	metrics.ReasoningDropped("chat", "mismatch")

	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metrics)
	problems, err := testutil.GatherAndLint(registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("lint problems: %v", problems)
	}
	gathered, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	help := make(map[string]string, len(gathered))
	for _, family := range gathered {
		help[family.GetName()] = family.GetHelp()
	}
	for _, family := range []string{
		"olp_tokens_total", "olp_cost_total", "olp_time_to_first_token_seconds", "olp_output_tokens_per_second",
		"olp_guardrail_decisions_total", "olp_guardrail_duration_seconds",
		"olp_cache_requests_total", "olp_cache_bytes_stored_total", "olp_cache_errors_total", "olp_reasoning_state_dropped_total",
	} {
		text, present := help[family]
		if !present {
			t.Errorf("%s was not exposed", family)
			continue
		}
		if text == "" {
			t.Errorf("%s has no help text", family)
		}
	}
}

func TestPositiveTokenBreakdown(t *testing.T) {
	metrics := NewBusinessMetrics(100, nil)
	labels := BusinessLabels{Route: "chat", ProviderKind: "stub"}
	input, output := int64(100), int64(10)
	read, creation, reasoning := int64(3), int64(4), int64(5)
	zero, negative := int64(0), int64(-1)
	metrics.Tokens(labels, &input, &output)
	metrics.TokenBreakdown(labels, &read, &creation, &reasoning)
	metrics.TokenBreakdown(BusinessLabels{Route: "empty"}, nil, &zero, &negative)
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metrics)
	if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
		t.Fatalf("lint problems %v, error %v", problems, err)
	}
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_tokens_total Observed provider attempt tokens; unknown usage is omitted.
# TYPE olp_tokens_total counter
olp_tokens_total{direction="input",provider_kind="stub",route="chat"} 100
olp_tokens_total{direction="output",provider_kind="stub",route="chat"} 10
# HELP olp_token_breakdown_total Observed provider attempt token subsets (cache reads, cache creation, reasoning); subsets of olp_tokens_total.
# TYPE olp_token_breakdown_total counter
olp_token_breakdown_total{kind="cache_creation",provider_kind="stub",route="chat"} 4
olp_token_breakdown_total{kind="cache_read",provider_kind="stub",route="chat"} 3
olp_token_breakdown_total{kind="reasoning",provider_kind="stub",route="chat"} 5
`), "olp_tokens_total", "olp_token_breakdown_total"); err != nil {
		t.Fatal(err)
	}
}

func TestBusinessMetricsHistogramBucketsAreMonotonicUnderConcurrency(t *testing.T) {
	t.Parallel()
	metrics := NewBusinessMetrics(1000, nil)
	labels := BusinessLabels{Route: "chat"}
	registry := prometheus.NewRegistry()
	registry.MustRegister(metrics)

	done := make(chan struct{})
	var writers sync.WaitGroup
	for g := range 4 {
		writers.Add(1)
		go func(worker int) {
			defer writers.Done()
			samples := []float64{0.005, 0.03, 0.1, 0.4, 1.5, 8, 45}
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
					metrics.FirstToken(labels, samples[(i+worker)%len(samples)], trace.SpanContext{})
				}
			}
		}(g)
	}
	for range 100 {
		families, err := registry.Gather()
		if err != nil {
			close(done)
			writers.Wait()
			t.Fatalf("Gather: %v", err)
		}
		for _, fam := range families {
			if fam.GetName() != "olp_time_to_first_token_seconds" {
				continue
			}
			for _, m := range fam.GetMetric() {
				h := m.GetHistogram()
				var prev uint64
				for _, b := range h.GetBucket() {
					if b.GetCumulativeCount() < prev {
						close(done)
						writers.Wait()
						t.Fatalf("non-monotonic bucket at le=%v: %d < %d", b.GetUpperBound(), b.GetCumulativeCount(), prev)
					}
					prev = b.GetCumulativeCount()
				}
				if h.GetSampleCount() < prev {
					close(done)
					writers.Wait()
					t.Fatalf("sample count %d < highest bucket %d", h.GetSampleCount(), prev)
				}
			}
		}
	}
	close(done)
	writers.Wait()
}

func TestRequestSeriesAtCapKeepCountingAndShareHistogramsAcrossKeys(t *testing.T) {
	t.Parallel()
	metrics := NewBusinessMetrics(17, []string{"key"})
	for _, key := range []string{"a", "b", "c", "a"} {
		metrics.Request(BusinessLabels{Route: "chat", Key: key}, "generation", 200, "", time.Second, trace.SpanContext{})
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(metrics)
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_metrics_series_active Business metric sample series admitted under the cap.
# TYPE olp_metrics_series_active gauge
olp_metrics_series_active 17
# HELP olp_metrics_series_overflow_total Observations refused because admitting new series would exceed the cap.
# TYPE olp_metrics_series_overflow_total counter
olp_metrics_series_overflow_total 1
# HELP olp_requests_total Completed gateway requests.
# TYPE olp_requests_total counter
olp_requests_total{error_kind="",key="a",operation="generation",route="chat",status_class="2xx"} 2
olp_requests_total{error_kind="",key="b",operation="generation",route="chat",status_class="2xx"} 1
`), "olp_metrics_series_active", "olp_metrics_series_overflow_total", "olp_requests_total"); err != nil {
		t.Fatal(err)
	}
}
