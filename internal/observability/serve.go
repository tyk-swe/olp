package observability

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

var (
	ready                  = metric.Gauge("olp_ready", "Whether the process currently satisfies the HTTP readiness contract.")
	readinessSnapshotAge   = metric.Gauge("olp_observability_readiness_snapshot_age_seconds", "Age of the last successful readiness snapshot.")
	metricsSnapshotAge     = metric.Gauge("olp_observability_metrics_snapshot_age_seconds", "Age of the last successful metrics snapshot.")
	readinessSnapshotFresh = metric.Gauge("olp_observability_readiness_snapshot_fresh", "Whether the readiness snapshot is fresh.")
	metricsSnapshotFresh   = metric.Gauge("olp_observability_metrics_snapshot_fresh", "Whether the metrics snapshot is fresh.")
)

// handler is the private observability listener. It has its own listener so a
// flooded public listener can never starve health checks.
type handler struct {
	cache   *Cache
	metrics http.Handler
}

func NewHandler(cache *Cache, live ...prometheus.Collector) (*handler, error) {
	registry := prometheus.NewRegistry()
	for _, collector := range append([]prometheus.Collector{collectors.NewGoCollector(), cache.collector()}, live...) {
		if err := registry.Register(collector); err != nil {
			return nil, err
		}
	}
	return &handler{cache: cache, metrics: scrapeHandler(registry)}, nil
}

func scrapeHandler(registry *prometheus.Registry) http.Handler {
	formats := expfmt.DefaultOpenMetricsAcceptedFormats()
	opts := promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError, AcceptedFormats: formats}
	metrics := promhttp.HandlerFor(registry, opts)
	protobuf := promhttp.HandlerFor(prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
		families, err := registry.Gather()
		for _, family := range families {
			switch family.GetName() {
			case "olp_request_duration_seconds", "olp_attempt_duration_seconds", "olp_time_to_first_token_seconds":
				for _, m := range family.Metric {
					removeDurationExemplar(m.GetHistogram())
				}
			}
		}
		return families, err
	}), opts)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch expfmt.NegotiateAccept(r.Header, formats...).FormatType() {
		case expfmt.TypeProtoDelim, expfmt.TypeProtoText, expfmt.TypeProtoCompact:
			protobuf.ServeHTTP(w, r)
		default:
			metrics.ServeHTTP(w, r)
		}
	})
}

func removeDurationExemplar(histogram *dto.Histogram) {
	for i, bucket := range histogram.GetBucket() {
		if bucket.Exemplar == nil {
			continue
		}
		if math.IsInf(bucket.GetUpperBound(), 1) {
			histogram.Bucket = histogram.Bucket[:i]
			return
		}
		bucket.Exemplar = nil
	}
}

func (h *handler) ServeMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health/live", h.live)
	mux.HandleFunc("GET /health/ready", h.ready)
	mux.HandleFunc("GET /metrics", h.serveMetrics)
	return mux
}

func (h *handler) live(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, liveHealth())
}

func (h *handler) ready(w http.ResponseWriter, _ *http.Request) {
	now := time.Now()
	snapshot := h.cache.readinessSnapshot()
	snapshot.attachFreshness(w, now)
	health, err := readyHealth(snapshot, now)
	if err != nil {
		httpkit.WriteProblem(w, err)
		return
	}
	writeJSON(w, http.StatusOK, health)
}

func (h *handler) serveMetrics(w http.ResponseWriter, r *http.Request) {
	h.cache.metricsSnapshot().attachFreshness(w, time.Now())
	h.metrics.ServeHTTP(w, r)
}

func readyHealth(snapshot snapshot[*health], now time.Time) (*health, error) {
	if snapshot.LastAttempt.IsZero() {
		return nil, problem.Fail(http.StatusServiceUnavailable, "observability_snapshot_unavailable", "No readiness snapshot has been collected.")
	}
	if now.Sub(snapshot.LastAttempt) > snapshotStaleAfter {
		return nil, problem.Fail(http.StatusServiceUnavailable, "observability_snapshot_stale", "The readiness snapshot is stale.")
	}
	if snapshot.Err != nil {
		return nil, readinessProblem(snapshot.Err)
	}
	if !snapshot.current(now) {
		return nil, problem.Fail(http.StatusServiceUnavailable, "observability_snapshot_stale", "The readiness snapshot is stale.")
	}
	if snapshot.Value == nil {
		return nil, problem.Fail(http.StatusServiceUnavailable, "observability_snapshot_unavailable", "No readiness snapshot has been collected.")
	}
	return snapshot.Value, nil
}

func readinessProblem(err error) error {
	message := err.Error()
	switch {
	case message == "runtime_generation_unavailable":
		return problem.Fail(http.StatusServiceUnavailable, "runtime_generation_unavailable", "No published runtime generation is installed.")
	case message == "api_key_authority_stale":
		return problem.Fail(http.StatusServiceUnavailable, "api_key_authority_stale", "API key authority is stale.")
	case message == "provider_transport_unavailable":
		return problem.Fail(http.StatusServiceUnavailable, "provider_transport_unavailable", "A pinned provider transport is unavailable.")
	case message == "database_unavailable" || strings.HasPrefix(message, "database_unavailable:"):
		return problem.Fail(http.StatusServiceUnavailable, "database_unavailable", "Database readiness check failed.")
	default:
		return problem.Fail(http.StatusServiceUnavailable, "readiness_unavailable", "The readiness check failed.")
	}
}

func (c *Cache) collector() prometheus.Collector {
	return metric.Collector(func() []prometheus.Metric {
		now := time.Now()
		readiness, metrics := c.readinessSnapshot(), c.metricsSnapshot()
		return append([]prometheus.Metric{
			ready.Sample(metric.Flag(readiness.current(now) && readiness.Value != nil)),
			readinessSnapshotAge.Sample(readiness.age(now)),
			metricsSnapshotAge.Sample(metrics.age(now)),
			readinessSnapshotFresh.Sample(metric.Flag(readiness.current(now))),
			metricsSnapshotFresh.Sample(metric.Flag(metrics.current(now))),
		}, metrics.Value...)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
