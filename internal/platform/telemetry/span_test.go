package telemetry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

type failedFlushWriter struct{ http.ResponseWriter }

func (failedFlushWriter) FlushError() error { return io.ErrClosedPipe }

func TestTracedRequestReturnsFlushError(t *testing.T) {
	t.Parallel()
	provider := sdktrace.NewTracerProvider()
	handler := admittedRequest(tracerFrom(provider), "local", Propagation{}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("flush returned %v, want the client write error", err)
		}
	}))
	handler.ServeHTTP(failedFlushWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestRequestSpanKeepsTerminalTiming(t *testing.T) {
	t.Parallel()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	const first, total = 123 * time.Millisecond, 456 * time.Millisecond
	handler := admittedRequest(tracerFrom(provider), "local", Propagation{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
		RequestFromContext(r.Context()).RecordTerminal(http.StatusNoContent, "", 1, first, total)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	attrs := attribute.NewSet(recorder.Ended()[0].Attributes()...)
	for key, want := range map[attribute.Key]time.Duration{attrFirstByteMS: first, attrTotalMS: total} {
		if got, ok := attrs.Value(key); !ok || got.AsInt64() != want.Milliseconds() {
			t.Errorf("%s = %v, want %d", key, got.AsInt64(), want.Milliseconds())
		}
	}
}

func TestNonRecordingRequestsSkipStageSpans(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	sampler := sdktrace.ParentBased(sdktrace.NeverSample(), sdktrace.WithLocalParentNotSampled(sdktrace.AlwaysSample()))
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sampler), sdktrace.WithSyncer(exporter))
	ctx, root := provider.Tracer("unsampled").Start(t.Context(), "request")
	defer root.End()
	allocs := testing.AllocsPerRun(20, func() {
		AdmissionQueue.Start(ctx).EndQueue("normal", true, false)
		CacheLookup.Start(ctx).EndLookup("miss", "")
		Guardrail.Start(ctx).EndGuardrail(guardrail.Evidence{}, 1)
		ExecuteTool.Start(ctx).EndTool("set", "search")
	})
	if allocs != 0 || len(exporter.GetSpans()) != 0 {
		t.Errorf("nonrecording request stages used %f allocations and exported %d spans", allocs, len(exporter.GetSpans()))
	}
}

func TestRequestSpanStatus(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		terminal    int
		class       string
		cancelled   bool
		want        codes.Code
		description string
	}{
		{"writer success", 200, 0, "", false, codes.Ok, ""},
		{"writer implicit ok", 0, 0, "", false, codes.Ok, ""},
		{"writer error", 500, 0, "", false, codes.Error, http.StatusText(500)},
		{"client cancelled", 200, 0, "", true, codes.Error, errorClassClientCancelled},
		{"terminal success", 500, 200, "", false, codes.Ok, ""},
		{"terminal cancelled after ok", 200, 200, "", true, codes.Error, errorClassClientCancelled},
		{"terminal error", 200, 500, "", false, codes.Error, http.StatusText(500)},
		{"terminal class", 200, 200, "upstream_failure", true, codes.Error, "upstream_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			handler := admittedRequest(tracerFrom(provider), "local", Propagation{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				} else {
					_, _ = w.Write([]byte("ok"))
				}
				if tc.terminal != 0 {
					RequestFromContext(r.Context()).RecordTerminal(tc.terminal, tc.class, 1, 0, 0)
				}
				if tc.cancelled {
					cancel()
				}
			}))
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil))
			spans := recorder.Ended()
			if len(spans) != 1 {
				t.Fatalf("got %d request spans", len(spans))
			}
			if status := spans[0].Status(); status.Code != tc.want || status.Description != tc.description {
				t.Errorf("got status %v, want %v %q", status, tc.want, tc.description)
			}
		})
	}
	t.Run("abort panic preserves terminal status", func(t *testing.T) {
		recorder := tracetest.NewSpanRecorder()
		provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
		handler := admittedRequest(tracerFrom(provider), "local", Propagation{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			RequestFromContext(r.Context()).RecordTerminal(http.StatusOK, "upstream_error", 1, 0, 0)
			panic(http.ErrAbortHandler)
		}))
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		if recovered != http.ErrAbortHandler {
			t.Fatalf("got panic %v, want http.ErrAbortHandler", recovered)
		}
		spans := recorder.Ended()
		if len(spans) != 1 {
			t.Fatalf("got %d request spans", len(spans))
		}
		if status := spans[0].Status(); status.Code != codes.Error || status.Description != "upstream_error" {
			t.Errorf("got status %v, want Error upstream_error", status)
		}
	})
	t.Run("panic before write records error", func(t *testing.T) {
		h := retainedTraces(t, Retention{KeepErrors: true})
		handler := admittedRequest(tracerFrom(h.provider), "local", Propagation{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom")
		}))
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		}()
		if recovered != "boom" {
			t.Fatalf("got panic %v, want boom", recovered)
		}
		if err := h.provider.ForceFlush(t.Context()); err != nil {
			t.Fatal(err)
		}
		spans := h.exporter.GetSpans()
		if len(spans) != 1 {
			t.Fatalf("got %d request spans", len(spans))
		}
		for _, event := range spans[0].Events {
			for _, attr := range event.Attributes {
				if attr.Value.AsString() == "boom" {
					t.Fatal("exported the panic message")
				}
			}
		}
		if status := spans[0].Status; status.Code != codes.Error || status.Description != "panic" {
			t.Errorf("got status %v, want Error panic", status)
		}
	})
}

func TestGenAIResponseAttributes(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	input, output, read, creation, reasoning := int64(11), int64(7), int64(3), int64(0), int64(2)
	u := Usage{InputTokens: &input, OutputTokens: &output, CacheReadTokens: &read, CacheCreationTokens: &creation, ReasoningTokens: &reasoning}
	delay := 125 * time.Millisecond
	handler := admittedRequest(tracerFrom(provider), "local", Propagation{}, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		request := RequestFromContext(r.Context())
		_, attempt := request.Attempt(r.Context(), "openai", "revision", "model")
		attempt.RecordUsage(u)
		attempt.RecordResponse("model", []string{"stop"}, &delay)
		attempt.Finish("success", 200)
		request.RecordResponse("openai", "model", u, []string{"stop"}, &delay)
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("got %d spans", len(spans))
	}
	for _, span := range spans {
		attrs := attribute.NewSet(span.Attributes()...)
		for _, want := range []attribute.KeyValue{
			semconv.GenAIUsageInputTokensKey.Int64(input), semconv.GenAIUsageOutputTokensKey.Int64(output),
			semconv.GenAIUsageCacheReadInputTokensKey.Int64(read), semconv.GenAIUsageCacheCreationInputTokensKey.Int64(creation),
			semconv.GenAIUsageReasoningOutputTokensKey.Int64(reasoning), semconv.GenAIResponseTimeToFirstChunk(delay.Seconds()),
		} {
			got, ok := attrs.Value(want.Key)
			if !ok || got != want.Value {
				t.Errorf("%s %s = %v, want %v", span.Name(), want.Key, got, want.Value)
			}
		}
	}
}
