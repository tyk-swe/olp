package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"golang.org/x/net/http/httpguts"

	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	exportTimeout       = 2 * time.Second
	exportQueueCapacity = 2048
	exportBatchSize     = 256
	exportScheduleDelay = 200 * time.Millisecond
)

var ambientOTLPHeaderVariables = []string{
	"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
	"OTEL_EXPORTER_OTLP_HEADERS",
}

type Propagation struct {
	Upstream      bool
	AcceptInbound bool
}

type Config struct {
	Endpoint    string
	HeadersFile string
	SampleRatio float64
	Retention   Retention
	Propagation Propagation
	Mode        string
	Version     string
}

type Handle struct {
	provider    *sdktrace.TracerProvider
	propagation Propagation
	metrics     *prometheus.Registry
}

func Install(cfg Config, lookupEnv func(string) (string, bool)) (*Handle, error) {
	dropped := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "olp_trace_export_dropped_total",
		Help: "Spans dropped before successful OTLP export.",
	}, []string{"reason"})
	exportFailed := dropped.WithLabelValues("export_error")
	queueFull := dropped.WithLabelValues("queue_full")
	exported := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "olp_trace_exported_spans_total", Help: "Spans in OTLP export batches that succeeded without error.",
	})
	decisions := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "olp_trace_retention_decisions_total", Help: "Root traces evaluated by the retention policy.",
	}, []string{"outcome"})
	retained := decisions.WithLabelValues("retained")
	discarded := decisions.WithLabelValues("discarded")
	metrics := prometheus.NewRegistry()
	metrics.MustRegister(dropped, exported, decisions)
	if cfg.Endpoint == "" {
		registerTraceGauges(metrics, nil, nil)
		return &Handle{metrics: metrics}, nil
	}
	if err := validateEndpoint(cfg.Endpoint); err != nil {
		return nil, err
	}
	headers, err := exportHeaders(cfg.HeadersFile, lookupEnv)
	if err != nil {
		return nil, err
	}
	exporter, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(cfg.Endpoint),
		otlptracehttp.WithTimeout(exportTimeout),
		otlptracehttp.WithHeaders(headers),
	)
	if err != nil {
		return nil, fmt.Errorf("otlp exporter: %w", err)
	}
	version := cfg.Version
	if version == "" {
		version = "dev"
	}
	queue := newBoundedSpanProcessor(&countingExporter{inner: exporter, exported: exported, dropped: exportFailed}, queueFull)
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))
	var processor sdktrace.SpanProcessor = queue
	var retention *retainingProcessor
	if cfg.Retention.KeepErrors || cfg.Retention.SlowerThan > 0 {
		sampler = retentionSampler{sampler}
		retention = newRetainingProcessor(queue, cfg.Retention, dropped.WithLabelValues("trace_limit"))
		retention.retained, retention.discarded = retained, discarded
		processor = retention
	}
	registerTraceGauges(metrics, queue, retention)
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(processor),
		sdktrace.WithSampler(sampler),
		sdktrace.WithResource(resource.NewSchemaless(
			attribute.String("service.name", "openllmproxy"),
			attribute.String("service.version", version),
			attribute.String("olp.process.mode", cfg.Mode),
		)),
	)
	return &Handle{provider: provider, propagation: cfg.Propagation, metrics: metrics}, nil
}

func registerTraceGauges(registry *prometheus.Registry, queue *boundedSpanProcessor, retention *retainingProcessor) {
	gauge := func(name, help string, read func() float64) {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: name, Help: help}, read))
	}
	gauge("olp_trace_export_queue_depth", "Spans waiting in the export queue.", func() float64 {
		if queue == nil {
			return 0
		}
		return float64(queue.queueDepth())
	})
	gauge("olp_trace_export_queue_capacity", "Maximum spans in the export queue.", func() float64 {
		if queue == nil {
			return 0
		}
		return float64(queue.queueCapacity())
	})
	gauge("olp_trace_retention_held_traces", "Traces awaiting a retention decision.", func() float64 {
		if retention == nil {
			return 0
		}
		return float64(retention.heldTraces.Load())
	})
	gauge("olp_trace_retention_held_spans", "Root and child spans held for retention decisions.", func() float64 {
		if retention == nil {
			return 0
		}
		return float64(retention.heldSpans.Load())
	})
}

func (h *Handle) Middleware(installationID string) func(http.Handler) http.Handler {
	if h.provider == nil {
		return withRequestID
	}
	return func(next http.Handler) http.Handler {
		return withRequestID(admittedRequest(tracerFrom(h.provider), installationID, h.propagation, next))
	}
}

func (h *Handle) Metrics() prometheus.Collector { return h.metrics }

func (h *Handle) Shutdown(ctx context.Context) error {
	if h.provider == nil {
		return nil
	}
	if err := h.provider.Shutdown(ctx); err != nil {
		return fmt.Errorf("trace exporter did not flush cleanly during shutdown: %w", err)
	}
	return nil
}

func validateEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return errors.New("OLP_OTLP_TRACES_ENDPOINT must be a valid URL")
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return errors.New("OLP_OTLP_TRACES_ENDPOINT must be an HTTP or HTTPS URL with a host")
	}
	if parsed.User != nil || parsed.Fragment != "" {
		return errors.New("OLP_OTLP_TRACES_ENDPOINT must not contain credentials or a fragment")
	}
	return nil
}

func exportHeaders(path string, lookupEnv func(string) (string, bool)) (map[string]string, error) {
	if path != "" {
		return loadHeaders(path)
	}
	for _, variable := range ambientOTLPHeaderVariables {
		raw, _ := lookupEnv(variable)
		if strings.TrimSpace(raw) == "" {
			continue
		}
		headers := make(map[string]string)
		for pair := range strings.SplitSeq(raw, ",") {
			key, encoded, ok := strings.Cut(pair, "=")
			name := strings.TrimSpace(key)
			value, err := url.PathUnescape(strings.TrimSpace(encoded))
			if !ok || err != nil || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
				return nil, fmt.Errorf("%s contains an invalid header", variable)
			}
			headers[name] = value
		}
		return headers, nil
	}
	return nil, nil
}

func loadHeaders(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	data, err := secrets.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("OLP_OTLP_HEADERS_FILE: %w", err)
	}
	var values map[string]string
	if err := json.Unmarshal(data, &values); err != nil {
		return nil, errors.New("OLP_OTLP_HEADERS_FILE must contain a JSON object of string values")
	}
	for name, value := range values {
		if !httpguts.ValidHeaderFieldName(name) {
			return nil, errors.New("OLP_OTLP_HEADERS_FILE contains an invalid header name")
		}
		if !httpguts.ValidHeaderFieldValue(value) {
			return nil, errors.New("OLP_OTLP_HEADERS_FILE contains an invalid header value")
		}
	}
	return values, nil
}
