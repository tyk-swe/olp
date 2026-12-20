package main

import (
	"math"
	"runtime"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/metric"
	"github.com/tyk-swe/olp/internal/release"
)

type runtimeSource struct {
	manager *release.Manager
	policy  *egress.Policy
}

func (r runtimeSource) HasHardLimits() bool { return r.manager.HasHardLimits() }

func (r runtimeSource) Probe() observability.RuntimeProbe {
	probe := observability.RuntimeProbe{AllTransports: true, AuthorityStale: r.manager.Authority().Stale}
	current := r.manager.Release()
	if current == nil || current.ID == "" || current.Snapshot() == nil {
		return probe
	}
	ordinal := current.Snapshot().Generation().Ordinal
	probe.Generation = &ordinal
	for _, provider := range current.Snapshot().Providers() {
		if provider.Connector().Validate(r.policy) != nil {
			probe.AllTransports = false
			return probe
		}
	}
	return probe
}

var (
	buildInfo         = metric.Gauge("olp_build_info", "Build and process metadata for this OpenLLMProxy instance.", "version", "mode", "region", "go_version")
	authorityAge      = metric.Gauge("olp_api_key_authority_age_seconds", "Seconds since the current authority read began; infinity before the first successful read.")
	desiredGeneration = metric.Gauge("olp_runtime_desired_generation", "Latest observed desired runtime generation.")
)

func buildInfoMetrics(version string, mode Mode, region string) prometheus.Collector {
	if version == "" {
		version = "dev"
	}
	return metric.Collector(func() []prometheus.Metric {
		return []prometheus.Metric{buildInfo.Sample(1, version, string(mode), region, runtime.Version())}
	})
}

func runtimeMetrics(rt *release.Manager) prometheus.Collector {
	return metric.Collector(func() []prometheus.Metric {
		status := rt.Authority()
		age := math.Inf(1)
		if status.Loaded && !status.ReadAt.IsZero() {
			age = time.Since(status.ReadAt).Seconds()
		}
		return []prometheus.Metric{authorityAge.Sample(age), desiredGeneration.Sample(float64(rt.DesiredGeneration()))}
	})
}
