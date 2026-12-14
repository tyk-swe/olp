package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"go.opentelemetry.io/otel/trace"

	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

type timedOutMetricsSource struct{}

func (timedOutMetricsSource) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, context.DeadlineExceeded
}

func (s timedOutMetricsSource) QueryRow(context.Context, string, ...any) pgx.Row { return s }

func (timedOutMetricsSource) Scan(...any) error { return context.DeadlineExceeded }

func (timedOutMetricsSource) Ping(context.Context) error { return context.DeadlineExceeded }

func (timedOutMetricsSource) Summary(context.Context, time.Time) (jobs.Summary, error) {
	return jobs.Summary{}, context.DeadlineExceeded
}

func TestTimedOutMetricsRefreshKeepsPreviousSnapshot(t *testing.T) {
	t.Parallel()
	cache := NewCache()
	record(&cache.metrics, []prometheus.Metric{requests5m.Sample(7)}, nil)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	source := timedOutMetricsSource{}
	cache.refreshMetrics(expired, &Sources{Store: source, Media: source})
	handler, err := NewHandler(cache)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler.ServeMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Header().Get(headerSnapshotFresh) != "0" || !strings.Contains(w.Body.String(), "olp_requests_5m 7\n") {
		t.Fatalf("timed out refresh did not keep the prior snapshot with stale freshness, got %q", w.Header().Get(headerSnapshotFresh))
	}
}

func TestManagementHealthReportsUnresolvedEvents(t *testing.T) {
	t.Parallel()
	snapshot := &health{requestMetadataHealth: requestMetadataHealth{RequestMetadataGatewayUnresolvedLowerBound: new(int64(7))}}
	if got := healthResponse(snapshot).RequestMetadataGatewayUnresolvedEventLowerBound.MustGet(); got != *snapshot.RequestMetadataGatewayUnresolvedLowerBound {
		t.Errorf("management reported %d unresolved events, snapshot reported %d", got, *snapshot.RequestMetadataGatewayUnresolvedLowerBound)
	}
}

func TestReadyHandlerDistinguishesFailureFromStaleAndUncollected(t *testing.T) {
	t.Parallel()
	const problemPrefix = "https://openllmproxy.dev/problems/"

	readProblem := func(t *testing.T, cache *Cache) (int, string, string) {
		t.Helper()
		handler, err := NewHandler(cache)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		var body struct {
			Type   string `json:"type"`
			Detail string `json:"detail"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode problem: %v (%q)", err, recorder.Body.String())
		}
		return recorder.Code, body.Type, body.Detail
	}

	t.Run("uncollected snapshot", func(t *testing.T) {
		t.Parallel()
		status, typ, _ := readProblem(t, NewCache())
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_unavailable" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("recent failure surfaces safe cause", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			err  error
			code string
		}{
			{errors.New("runtime_generation_unavailable"), "runtime_generation_unavailable"},
			{errors.New("api_key_authority_stale"), "api_key_authority_stale"},
			{errors.New("provider_transport_unavailable"), "provider_transport_unavailable"},
			{errors.New("database_unavailable: worker tasks: dial tcp 10.0.0.1:5432: i/o timeout"), "database_unavailable"},
			{errors.New("unexpected internal error"), "readiness_unavailable"},
		} {
			cache := NewCache()
			record(&cache.readiness, nil, tc.err)
			status, typ, detail := readProblem(t, cache)
			if status != http.StatusServiceUnavailable || typ != problemPrefix+tc.code {
				t.Errorf("%v: got status=%d type=%q, want 503 %s", tc.err, status, typ, problemPrefix+tc.code)
			}
			if tc.code == "database_unavailable" && detail != "Database readiness check failed." {
				t.Errorf("database failure leaked detail %q", detail)
			}
		}
	})

	t.Run("stale failure reports stale snapshot", func(t *testing.T) {
		t.Parallel()
		cache := NewCache()
		stale := time.Now().Add(-snapshotStaleAfter - time.Second)
		cache.readiness.Store(&snapshot[*health]{
			Err:         errors.New("runtime_generation_unavailable"),
			LastAttempt: stale,
		})
		status, typ, _ := readProblem(t, cache)
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_stale" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("stale success reports stale snapshot", func(t *testing.T) {
		t.Parallel()
		cache := NewCache()
		stale := time.Now().Add(-snapshotStaleAfter - time.Second)
		cache.readiness.Store(&snapshot[*health]{
			Value:       &health{Status: statusOK},
			LastAttempt: stale,
			LastSuccess: stale,
		})
		status, typ, _ := readProblem(t, cache)
		if status != http.StatusServiceUnavailable || typ != problemPrefix+"observability_snapshot_stale" {
			t.Fatalf("got status=%d type=%q", status, typ)
		}
	})

	t.Run("same-tick failure after success is not fresh", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		snap := snapshot[*health]{
			Value:       &health{Status: statusOK},
			Err:         errors.New("runtime_generation_unavailable"),
			LastAttempt: now,
			LastSuccess: now,
		}
		if snap.current(now) {
			t.Fatal("snapshot with Err reported current=true")
		}
		cache := NewCache()
		cache.readiness.Store(&snap)
		handler, err := NewHandler(cache)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeMux().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get(headerSnapshotFresh) != "0" {
			t.Fatalf("got status=%d fresh=%q", recorder.Code, recorder.Header().Get(headerSnapshotFresh))
		}
	})
}

func TestDurationTraceExemplars(t *testing.T) {
	t.Parallel()
	business := telemetry.NewBusinessMetrics(200, nil)
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}, TraceFlags: trace.FlagsSampled})
	for _, sample := range []struct {
		route string
		sc    trace.SpanContext
	}{{"sampled", sc}, {"unsampled", sc.WithTraceFlags(0)}} {
		labels := telemetry.BusinessLabels{Route: sample.route, ProviderKind: "stub"}
		business.Request(labels, "generation", 200, "", time.Second, sample.sc)
		business.Attempt(labels, "success", 200, time.Hour, sample.sc)
		business.FirstToken(labels, 0.25, sample.sc)
	}
	handler, err := NewHandler(NewCache(), business)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []expfmt.Format{expfmt.FmtProtoDelim, expfmt.FmtProtoText, expfmt.FmtProtoCompact} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Accept", string(format)+", application/openmetrics-text;q=0.1")
		recorder := httptest.NewRecorder()
		handler.ServeMux().ServeHTTP(recorder, req)
		encoding := expfmt.Format(recorder.Header().Get("Content-Type")).FormatType()
		if recorder.Code != http.StatusOK || encoding != format.FormatType() {
			t.Fatalf("negotiating %s: %d %s", format, recorder.Code, recorder.Header().Get("Content-Type"))
		}
		if format == expfmt.FmtProtoDelim {
			verifyDurationSamples(t, recorder.Body.Bytes())
		}
		body := recorder.Body.String()
		if !strings.Contains(body, "olp_request_duration_seconds") || !strings.Contains(body, "olp_attempt_duration_seconds") || !strings.Contains(body, "olp_time_to_first_token_seconds") || strings.Contains(body, "trace_id") {
			t.Errorf("%s did not serve all duration histograms without trace exemplars", format)
		}
	}
	for _, format := range []struct {
		mime  string
		count int
	}{{"text/plain", 0}, {"application/openmetrics-text", 3}} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.Header.Set("Accept", format.mime)
		handler.ServeMux().ServeHTTP(recorder, req)
		count := 0
		for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
			if !strings.Contains(line, `# {trace_id="`+sc.TraceID().String()+`"}`) {
				continue
			}
			count++
			if !(strings.HasPrefix(line, "olp_request_duration_seconds_bucket{") || strings.HasPrefix(line, "olp_attempt_duration_seconds_bucket{") || strings.HasPrefix(line, "olp_time_to_first_token_seconds_bucket{")) || !strings.Contains(line, `route="sampled"`) {
				t.Fatalf("unexpected trace exemplar: %s", line)
			}
		}
		if count != format.count {
			t.Errorf("%s had %d exemplars, want %d", format.mime, count, format.count)
		}
	}
}

func verifyDurationSamples(t *testing.T, data []byte) {
	t.Helper()
	decoder := expfmt.NewDecoder(bytes.NewReader(data), expfmt.FmtProtoDelim)
	var samples int
	for {
		var family dto.MetricFamily
		err := decoder.Decode(&family)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var expectedSum float64
		switch family.GetName() {
		case "olp_request_duration_seconds":
			expectedSum = time.Second.Seconds()
		case "olp_attempt_duration_seconds":
			expectedSum = time.Hour.Seconds()
		case "olp_time_to_first_token_seconds":
			expectedSum = 0.25
		default:
			continue
		}
		for _, sample := range family.GetMetric() {
			histogram := sample.GetHistogram()
			if histogram.GetSampleCount() != 1 || histogram.GetSampleSum() != expectedSum || len(histogram.GetBucket()) == 0 || math.IsInf(histogram.Bucket[len(histogram.Bucket)-1].GetUpperBound(), 1) {
				t.Fatalf("duration sample changed in protobuf: %v", sample)
			}
			samples++
		}
	}
	if samples != 6 {
		t.Fatalf("got %d protobuf duration samples, want three per route", samples)
	}
}

type reachableStore struct{ timedOutMetricsSource }

func (reachableStore) Ping(context.Context) error { return nil }

type testRuntime struct{ RuntimeProbe }

func (r testRuntime) Probe() RuntimeProbe { return r.RuntimeProbe }
func (testRuntime) HasHardLimits() bool   { return false }

func TestReadinessWithUnavailableDiagnostics(t *testing.T) {
	t.Parallel()
	generation := int64(42)
	store := reachableStore{}
	for _, tc := range []struct {
		name       string
		runtime    RuntimeProbe
		wantStatus int
		wantMetric string
	}{
		{"serving", RuntimeProbe{Generation: &generation, AllTransports: true}, http.StatusOK, "1"},
		{"missing release", RuntimeProbe{AllTransports: true}, http.StatusServiceUnavailable, "0"},
		{"stale authority", RuntimeProbe{Generation: &generation, AuthorityStale: true, AllTransports: true}, http.StatusServiceUnavailable, "0"},
		{"unusable transport", RuntimeProbe{Generation: &generation}, http.StatusOK, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := NewCache()
			sources := &Sources{Store: store, Media: store, Runtime: testRuntime{tc.runtime}, ServesGateway: true, Limiter: store}
			cache.refreshDiagnostics(t.Context(), sources)
			cache.refreshReadiness(t.Context(), sources, slog.New(slog.DiscardHandler))
			handler, err := NewHandler(cache)
			if err != nil {
				t.Fatal(err)
			}
			mux := handler.ServeMux()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health/ready", nil))
			if w.Code != tc.wantStatus {
				t.Fatalf("readiness %d, %s", w.Code, w.Body)
			}
			metrics := httptest.NewRecorder()
			mux.ServeHTTP(metrics, httptest.NewRequest(http.MethodGet, "/metrics", nil))
			if !strings.Contains(metrics.Body.String(), "olp_ready "+tc.wantMetric+"\n") {
				t.Errorf("olp_ready disagrees with HTTP %d", w.Code)
			}
			if w.Code != http.StatusOK {
				return
			}
			if !tc.runtime.AllTransports && !strings.Contains(w.Body.String(), `"provider_transports":"degraded"`) {
				t.Errorf("missing transport degradation: %s", w.Body)
			}
			management, err := json.Marshal(healthResponse(cache.readinessSnapshot().Value))
			if err != nil {
				t.Fatal(err)
			}
			for _, data := range [][]byte{w.Body.Bytes(), management} {
				var body map[string]json.RawMessage
				if err := json.Unmarshal(data, &body); err != nil {
					t.Fatal(err)
				}
				for key, want := range map[string]string{
					"status": `"degraded"`, "database": `"ok"`, "limits": `"ok"`, "media_reconciliation": `"unknown"`,
					"request_metadata_consumer": `"unknown"`, "asynchronous_plane": `"unknown"`, "asynchronous_plane_drained": "false",
					"request_metadata_complete": "false", "media_reconciliation_pending": "null", "worker_tasks_stale": "null",
					"request_metadata_consumer_pending_events": "null", "request_metadata_gateway_unresolved_epochs": "null",
					"request_metadata_recovered_events_total": "null",
				} {
					if string(body[key]) != want {
						t.Errorf("%s got %s, want %s", key, body[key], want)
					}
				}
			}
		})
	}
}
