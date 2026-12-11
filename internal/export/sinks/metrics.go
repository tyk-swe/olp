package sinks

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

var (
	pending    = metric.Gauge("olp_managed_export_pending", "Managed export deliveries awaiting delivery per sink.", "sink")
	lag        = metric.Gauge("olp_managed_export_lag_seconds", "Age of the oldest pending managed export delivery per enabled sink.", "sink")
	deliveries = metric.Counter("olp_managed_export_deliveries_total", "Managed export delivery outcomes per sink.", "sink", "outcome")
)

const metricsSQL = `SELECT s.id::text, s.enabled, count(d.sink_id),
	GREATEST(COALESCE(EXTRACT(epoch FROM now() - min(d.created_at) FILTER (WHERE d.stream = ANY(s.streams) AND d.expires_at > now())), 0), 0)::double precision,
	s.delivered_total, s.failed_total, s.expired_total
	FROM olp.managed_export_sinks s
	LEFT JOIN olp.managed_export_deliveries d ON d.sink_id = s.id AND d.status = 'pending'
	WHERE s.retired_at IS NULL
	GROUP BY s.id`

func Metrics(ctx context.Context, pool database.Queryer) []prometheus.Metric {
	if pool == nil {
		return nil
	}
	return metric.Rows(ctx, pool, metricsSQL, func(row pgx.CollectableRow) ([]prometheus.Metric, error) {
		var sink string
		var enabled bool
		var count, delivered, failed, expired int64
		var age float64
		if err := row.Scan(&sink, &enabled, &count, &age, &delivered, &failed, &expired); err != nil {
			return nil, err
		}
		samples := []prometheus.Metric{
			pending.Sample(float64(count), sink),
			deliveries.Sample(float64(delivered), sink, "delivered"),
			deliveries.Sample(float64(failed), sink, "failed"),
			deliveries.Sample(float64(expired), sink, "expired"),
		}
		if enabled {
			return append(samples, lag.Sample(age, sink)), nil
		}
		return samples, nil
	})
}
