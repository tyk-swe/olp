package code

import (
	"slices"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

const unknownBetaMetricLabel = "other"

var (
	betaRefusals = metric.Counter(
		"olp_code_beta_refusals_total",
		"Newly refused Anthropic-Beta header tokens recorded by the code-mode beta guard.",
		"profile", "beta",
	)
	betaSuppressedActive = metric.Gauge(
		"olp_code_beta_suppressed_active",
		"Active non-expired suppressed Anthropic-Beta token entries in the code-mode beta guard cache.",
	)
)

type betaRefusalKey struct {
	profile string
	beta    string
}

type betaGuardMetrics struct {
	mu       sync.Mutex
	refusals map[betaRefusalKey]uint64
}

func newBetaGuardMetrics() *betaGuardMetrics {
	return &betaGuardMetrics{
		refusals: make(map[betaRefusalKey]uint64),
	}
}

func (m *betaGuardMetrics) incRefusal(profile, beta string) {
	if m == nil {
		return
	}
	key := betaRefusalKey{profile: profile, beta: beta}
	m.mu.Lock()
	if m.refusals == nil {
		m.refusals = make(map[betaRefusalKey]uint64)
	}
	m.refusals[key]++
	m.mu.Unlock()
}

func (m *betaGuardMetrics) collect() []prometheus.Metric {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if len(m.refusals) == 0 {
		m.mu.Unlock()
		return nil
	}
	keys := make([]betaRefusalKey, 0, len(m.refusals))
	for k := range m.refusals {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b betaRefusalKey) int {
		if c := strings.Compare(a.profile, b.profile); c != 0 {
			return c
		}
		return strings.Compare(a.beta, b.beta)
	})
	out := make([]prometheus.Metric, 0, len(keys))
	for _, k := range keys {
		out = append(out, betaRefusals.Sample(float64(m.refusals[k]), k.profile, k.beta))
	}
	m.mu.Unlock()
	return out
}

func betaProfileLabel(profile cloak.Profile) string {
	p := strings.TrimSpace(string(profile))
	if p == "" {
		return "unknown"
	}
	return p
}

func betaTokenMetricLabel(token string) string {
	trimmed := strings.TrimSpace(token)
	if cloak.IsManagedClaudeBeta(trimmed) {
		return trimmed
	}
	return unknownBetaMetricLabel
}

// Metrics returns a Prometheus collector exposing code-mode beta guard refusal
// counters and the active suppressed beta gauge.
func (f *Forwarder) Metrics() prometheus.Collector {
	return metric.Collector(func() []prometheus.Metric {
		active := 0
		if f != nil && f.cloak != nil {
			active = f.cloak.ActiveSuppressedBetaCount()
		}
		out := []prometheus.Metric{
			betaSuppressedActive.Sample(float64(active)),
		}
		if f != nil && f.betaMetrics != nil {
			out = append(out, f.betaMetrics.collect()...)
		}
		return out
	})
}

func (f *Forwarder) recordBetaRefusal(attempt *codeAttempt, status int, body []byte) {
	if f == nil || f.cloak == nil || attempt == nil {
		return
	}
	upstreamKey := attempt.upstreamKey()
	fresh := f.cloak.RecordBetaRefusal(upstreamKey, status, body)
	if len(fresh) == 0 {
		return
	}
	profile := betaProfileLabel(attempt.targetCloakProfile())
	for _, token := range fresh {
		if f.betaMetrics != nil {
			f.betaMetrics.incRefusal(profile, betaTokenMetricLabel(token))
		}
		if f.log != nil {
			f.log.Warn(
				"upstream refused anthropic beta token",
				"profile", profile,
				"upstream_key", upstreamKey,
				"beta", token,
				"managed", cloak.IsManagedClaudeBeta(token),
				"status", status,
			)
		}
	}
}
