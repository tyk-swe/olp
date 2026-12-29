package telemetry

import (
	"errors"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

var (
	durationBuckets           = []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	overheadBuckets           = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1}
	businessLatencyBuckets    = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30}
	businessThroughputBuckets = []float64{1, 5, 10, 25, 50, 100, 250, 500, 1000}
	tenantLabelNames          = []string{"project", "key", "end_user"}
)

type BusinessLabels struct {
	Route        string
	ProviderKind string
	Project      string
	Key          string
	EndUser      string
}

func (l BusinessLabels) tenant(name string) string {
	switch name {
	case "project":
		return l.Project
	case "key":
		return l.Key
	default:
		return l.EndUser
	}
}

type businessFamilies struct {
	reasoningDrops                                                 *prometheus.Desc
	requests, requestDuration, attempts, attemptDuration, overhead *prometheus.Desc
	tokens, tokenBreakdown, cost, firstToken, outputRate           *prometheus.Desc
	guardrailDecisions, guardrailDuration                          *prometheus.Desc
	cacheRequests, cacheBytesStored, cacheErrors, cacheWriteDrops  *prometheus.Desc
	seriesActive, seriesOverflow                                   *prometheus.Desc
}

func newBusinessFamilies(tenants []string) businessFamilies {
	desc := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, append(append([]string{"route"}, labels...), tenants...), nil)
	}
	histogram := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, append([]string{"route"}, labels...), nil)
	}
	return businessFamilies{
		reasoningDrops:     desc("olp_reasoning_state_dropped_total", "Translated reasoning lost during replay or delivery.", "reason"),
		requests:           desc("olp_requests_total", "Completed gateway requests.", "operation", "status_class", "error_kind"),
		attempts:           desc("olp_attempts_total", "Upstream attempts.", "provider_kind", "outcome_class", "upstream_status_class"),
		requestDuration:    histogram("olp_request_duration_seconds", "Time to complete a gateway request.", "outcome"),
		attemptDuration:    histogram("olp_attempt_duration_seconds", "Time to complete an upstream attempt.", "provider_kind", "outcome_class"),
		overhead:           histogram("olp_gateway_overhead_seconds", "Request time outside admission queue waits and upstream attempts."),
		tokens:             desc("olp_tokens_total", "Observed provider attempt tokens; unknown usage is omitted.", "provider_kind", "direction"),
		tokenBreakdown:     desc("olp_token_breakdown_total", "Observed provider attempt token subsets (cache reads, cache creation, reasoning); subsets of olp_tokens_total.", "provider_kind", "kind"),
		cost:               desc("olp_cost_total", "Approximate process-local cost from pinned attempt prices, not the durable ledger.", "currency"),
		firstToken:         desc("olp_time_to_first_token_seconds", "Time to first meaningful streaming output token."),
		outputRate:         desc("olp_output_tokens_per_second", "Observed streaming output tokens per second after first meaningful output."),
		guardrailDecisions: desc("olp_guardrail_decisions_total", "Guardrail decisions by phase, action and outcome.", "phase", "action", "outcome"),
		guardrailDuration:  desc("olp_guardrail_duration_seconds", "Guardrail evaluation duration by phase, action and outcome.", "phase", "action", "outcome"),
		cacheRequests:      desc("olp_cache_requests_total", "Response cache lookups by result.", "result"),
		cacheBytesStored:   desc("olp_cache_bytes_stored_total", "Response bytes written to the response cache."),
		cacheWriteDrops:    desc("olp_cache_writes_dropped_total", "Response cache writes skipped due to saturation or shutdown."),
		cacheErrors:        desc("olp_cache_errors_total", "Response cache operations that failed."),
		seriesActive:       prometheus.NewDesc("olp_metrics_series_active", "Business metric sample series admitted under the cap.", nil, nil),
		seriesOverflow:     prometheus.NewDesc("olp_metrics_series_overflow_total", "Observations refused because admitting new series would exceed the cap.", nil, nil),
	}
}

type businessSeries struct {
	desc     *prometheus.Desc
	labels   []string
	value    atomic.Uint64
	buckets  []float64
	counts   []atomic.Uint64
	exemplar atomic.Pointer[prometheus.Exemplar]
}

func (s *businessSeries) addFloat(delta float64) {
	for {
		old := s.value.Load()
		next := math.Float64bits(math.Float64frombits(old) + delta)
		if s.value.CompareAndSwap(old, next) {
			return
		}
	}
}

func (s *businessSeries) observe(value float64) {
	s.addFloat(value)
	if s.buckets == nil {
		return
	}
	idx := sort.SearchFloat64s(s.buckets, value)
	s.counts[idx].Add(1)
}

func (s *businessSeries) recordExemplar(sc trace.SpanContext, value float64) {
	if s == nil || !sc.IsSampled() || !sc.IsValid() {
		return
	}
	s.exemplar.Store(&prometheus.Exemplar{Labels: prometheus.Labels{"trace_id": sc.TraceID().String()}, Value: value, Timestamp: time.Now()})
}

type BusinessMetrics struct {
	families businessFamilies
	tenants  []string
	cap      int
	mu       sync.RWMutex
	used     int
	series   map[string]*businessSeries
	overflow atomic.Uint64
}

func ParseMetricsTenantLabels(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	labels := strings.Split(raw, ",")
	requested := make([]string, 0, len(labels))
	for _, label := range labels {
		name := strings.ToLower(strings.TrimSpace(label))
		if name == "" || slices.Contains(requested, name) {
			continue
		}
		if !slices.Contains(tenantLabelNames, name) {
			return nil, errors.New("accepts project, key and end_user")
		}
		requested = append(requested, name)
	}
	return slices.DeleteFunc(slices.Clone(tenantLabelNames), func(name string) bool { return !slices.Contains(requested, name) }), nil
}

func NewBusinessMetrics(seriesCap int, tenants []string) *BusinessMetrics {
	return &BusinessMetrics{families: newBusinessFamilies(tenants), tenants: slices.Clone(tenants), cap: seriesCap, series: map[string]*businessSeries{}}
}

type businessFamily uint8

const (
	familyTokens businessFamily = iota + 1
	familyTokenBreakdown
	familyCost
	familyFirstToken
	familyOutputRate
	familyGuardrailDecisions
	familyGuardrailDuration
	familyCacheRequests
	familyCacheBytesStored
	familyCacheErrors
	familyCacheWriteDrops
	familyRequests
	familyAttempts
	familyRequestDuration
	familyAttemptDuration
	familyOverhead
	familyReasoningDrops
)

func (m *BusinessMetrics) tenantLabels(family businessFamily) []string {
	switch family {
	case familyRequestDuration, familyAttemptDuration, familyOverhead:
		return nil
	default:
		return m.tenants
	}
}

func labelValues(tenants []string, l BusinessLabels, extra ...string) []string {
	values := make([]string, 0, 1+len(extra)+len(tenants))
	values = append(values, l.Route)
	values = append(values, extra...)
	for _, tenant := range tenants {
		values = append(values, l.tenant(tenant))
	}
	return values
}

func appendSeriesKey(dst []byte, tenants []string, family businessFamily, l BusinessLabels, extra ...string) []byte {
	dst = append(dst, byte(family))
	dst = append(dst, l.Route...)
	for _, value := range extra {
		dst = append(dst, 0xff)
		dst = append(dst, value...)
	}
	for _, tenant := range tenants {
		dst = append(dst, 0xff)
		dst = append(dst, l.tenant(tenant)...)
	}
	return dst
}

func (m *BusinessMetrics) add(family businessFamily, desc *prometheus.Desc, l BusinessLabels, value float64, buckets []float64, extra ...string) *businessSeries {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return nil
	}
	var keyBuf [192]byte
	tenants := m.tenantLabels(family)
	keyBytes := appendSeriesKey(keyBuf[:0], tenants, family, l, extra...)
	m.mu.RLock()
	series := m.series[string(keyBytes)]
	m.mu.RUnlock()
	if series != nil {
		series.observe(value)
		return series
	}
	key := string(keyBytes)
	m.mu.Lock()
	series = m.series[key]
	if series == nil {
		weight := 1
		if buckets != nil {
			weight = len(buckets) + 3
		}
		if m.used+weight > m.cap {
			m.mu.Unlock()
			m.overflow.Add(1)
			return nil
		}
		var counts []atomic.Uint64
		if buckets != nil {
			counts = make([]atomic.Uint64, len(buckets)+1)
		}
		series = &businessSeries{desc: desc, labels: labelValues(tenants, l, extra...), buckets: buckets, counts: counts}
		m.series[key] = series
		m.used += weight
	}
	m.mu.Unlock()
	series.observe(value)
	return series
}

func (m *BusinessMetrics) Request(l BusinessLabels, operation string, status int, kind problem.ErrorKind, duration time.Duration, sc trace.SpanContext) {
	if m == nil {
		return
	}
	outcome := "success"
	if kind != "" {
		outcome = "error"
	}
	m.add(familyRequests, m.families.requests, l, 1, nil, operation, statusClass(status), string(kind))
	m.add(familyRequestDuration, m.families.requestDuration, l, duration.Seconds(), durationBuckets, outcome).recordExemplar(sc, duration.Seconds())
}

func (m *BusinessMetrics) Attempt(l BusinessLabels, outcome string, status int, duration time.Duration, sc trace.SpanContext) {
	if m == nil {
		return
	}
	upstreamClass := ""
	if status != 0 {
		upstreamClass = statusClass(status)
	}
	m.add(familyAttempts, m.families.attempts, l, 1, nil, l.ProviderKind, outcome, upstreamClass)
	m.add(familyAttemptDuration, m.families.attemptDuration, l, duration.Seconds(), durationBuckets, l.ProviderKind, outcome).recordExemplar(sc, duration.Seconds())
}

func (m *BusinessMetrics) Overhead(l BusinessLabels, elapsed time.Duration) {
	if m != nil {
		m.add(familyOverhead, m.families.overhead, l, max(0, elapsed.Seconds()), overheadBuckets)
	}
}

func (m *BusinessMetrics) Tokens(l BusinessLabels, input, output *int64) {
	if m == nil || l.Route == "" {
		return
	}
	if input != nil && *input >= 0 {
		m.add(familyTokens, m.families.tokens, l, float64(*input), nil, l.ProviderKind, "input")
	}
	if output != nil && *output >= 0 {
		m.add(familyTokens, m.families.tokens, l, float64(*output), nil, l.ProviderKind, "output")
	}
}

func (m *BusinessMetrics) TokenBreakdown(l BusinessLabels, cacheRead, cacheCreation, reasoning *int64) {
	if m == nil || l.Route == "" {
		return
	}
	if cacheRead != nil && *cacheRead > 0 {
		m.add(familyTokenBreakdown, m.families.tokenBreakdown, l, float64(*cacheRead), nil, l.ProviderKind, "cache_read")
	}
	if cacheCreation != nil && *cacheCreation > 0 {
		m.add(familyTokenBreakdown, m.families.tokenBreakdown, l, float64(*cacheCreation), nil, l.ProviderKind, "cache_creation")
	}
	if reasoning != nil && *reasoning > 0 {
		m.add(familyTokenBreakdown, m.families.tokenBreakdown, l, float64(*reasoning), nil, l.ProviderKind, "reasoning")
	}
}

func (m *BusinessMetrics) Cost(l BusinessLabels, currency string, amount float64) {
	if m != nil && l.Route != "" && currency != "" {
		m.add(familyCost, m.families.cost, l, amount, nil, currency)
	}
}

func (m *BusinessMetrics) FirstToken(l BusinessLabels, seconds float64, sc trace.SpanContext) {
	if m != nil && l.Route != "" {
		m.add(familyFirstToken, m.families.firstToken, l, seconds, businessLatencyBuckets).recordExemplar(sc, seconds)
	}
}

func (m *BusinessMetrics) OutputRate(l BusinessLabels, tokens int64, seconds float64) {
	if m != nil && l.Route != "" && tokens >= 0 && seconds > 0 {
		m.add(familyOutputRate, m.families.outputRate, l, float64(tokens)/seconds, businessThroughputBuckets)
	}
}

// Guardrail records bounded execution labels; it never accepts matched values.
func (m *BusinessMetrics) Guardrail(l BusinessLabels, phase, action, outcome string, latencyMS int64) {
	if m == nil {
		return
	}
	m.add(familyGuardrailDecisions, m.families.guardrailDecisions, l, 1, nil, phase, action, outcome)
	m.add(familyGuardrailDuration, m.families.guardrailDuration, l, float64(latencyMS)/1000, businessLatencyBuckets, phase, action, outcome)
}

// Cache records bounded, content-free cache outcome metrics.
func (m *BusinessMetrics) Cache(route, result string, storedBytes int, failed bool) {
	if m == nil || route == "" {
		return
	}
	l := BusinessLabels{Route: route}
	m.add(familyCacheRequests, m.families.cacheRequests, l, 1, nil, result)
	m.CacheWrite(route, storedBytes, failed, false)
}

// CacheWrite updates storage metrics independently of the request outcome.
func (m *BusinessMetrics) CacheWrite(route string, storedBytes int, failed, dropped bool) {
	if m == nil || route == "" {
		return
	}
	l := BusinessLabels{Route: route}
	if dropped {
		m.add(familyCacheWriteDrops, m.families.cacheWriteDrops, l, 1, nil)
	}
	if storedBytes > 0 {
		m.add(familyCacheBytesStored, m.families.cacheBytesStored, l, float64(storedBytes), nil)
	}
	if failed {
		m.add(familyCacheErrors, m.families.cacheErrors, l, 1, nil)
	}
}

func (m *BusinessMetrics) ReasoningDropped(route, reason string) {
	if m != nil {
		m.add(familyReasoningDrops, m.families.reasoningDrops, BusinessLabels{Route: route}, 1, nil, reason)
	}
}

func (m *BusinessMetrics) Describe(ch chan<- *prometheus.Desc) {
	f := m.families
	for _, desc := range []*prometheus.Desc{f.reasoningDrops, f.requests, f.requestDuration, f.attempts, f.attemptDuration, f.overhead, f.tokens, f.tokenBreakdown, f.cost, f.firstToken, f.outputRate, f.guardrailDecisions, f.guardrailDuration, f.cacheRequests, f.cacheBytesStored, f.cacheErrors, f.cacheWriteDrops, f.seriesActive, f.seriesOverflow} {
		ch <- desc
	}
}

func (m *BusinessMetrics) Collect(ch chan<- prometheus.Metric) {
	m.mu.RLock()
	snapshot := slices.Collect(maps.Values(m.series))
	used := m.used
	m.mu.RUnlock()
	for _, s := range snapshot {
		ch <- s.metric()
	}
	ch <- prometheus.MustNewConstMetric(m.families.seriesActive, prometheus.GaugeValue, float64(used))
	ch <- prometheus.MustNewConstMetric(m.families.seriesOverflow, prometheus.CounterValue, float64(m.overflow.Load()))
}

func (s *businessSeries) metric() prometheus.Metric {
	m, err := s.build()
	if err != nil {
		return prometheus.NewInvalidMetric(s.desc, err)
	}
	return m
}

func (s *businessSeries) build() (prometheus.Metric, error) {
	exemplar := s.exemplar.Load()
	val := math.Float64frombits(s.value.Load())
	if s.buckets == nil {
		return prometheus.NewConstMetric(s.desc, prometheus.CounterValue, val, s.labels...)
	}
	buckets := make(map[float64]uint64, len(s.buckets))
	var running uint64
	for i, bound := range s.buckets {
		running += s.counts[i].Load()
		buckets[bound] = running
	}
	total := running + s.counts[len(s.buckets)].Load()
	histogram, err := prometheus.NewConstHistogram(s.desc, total, val, buckets, s.labels...)
	if err != nil || exemplar == nil {
		return histogram, err
	}
	return prometheus.NewMetricWithExemplars(histogram, *exemplar)
}
