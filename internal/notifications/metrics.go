package notifications

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

var (
	deliveryCounts   = metric.Gauge("olp_notification_deliveries", "Current notification deliveries by status.", "status")
	oldestPendingAge = metric.Gauge("olp_notification_deliveries_oldest_pending_age_seconds", "Age of the oldest retryable notification delivery for enabled rules and destinations.")
)

const metricsSQL = `SELECT
	count(*) FILTER (WHERE status = 'pending'),
	count(*) FILTER (WHERE status = 'delivered'),
	count(*) FILTER (WHERE status = 'failed'),
	count(*) FILTER (WHERE status = 'cancelled'),
	GREATEST(COALESCE(EXTRACT(epoch FROM now() - (
		SELECT min(v.created_at)
		FROM olp.notification_deliveries v
		JOIN olp.notification_rules r ON r.id = v.rule_id
		JOIN olp.notification_destinations d ON d.id = r.destination_id
		WHERE v.status IN ('pending', 'failed') AND v.attempts < $1 AND r.enabled AND d.enabled
	)), 0), 0)::double precision
	FROM olp.notification_deliveries`

func Metrics(ctx context.Context, pool database.Queryer) []prometheus.Metric {
	if pool == nil {
		return nil
	}
	var pending, delivered, failed, cancelled int64
	var age float64
	if err := pool.QueryRow(ctx, metricsSQL, maxDeliveryAttempts).Scan(&pending, &delivered, &failed, &cancelled, &age); err != nil {
		return nil
	}
	return []prometheus.Metric{
		deliveryCounts.Sample(float64(pending), "pending"),
		deliveryCounts.Sample(float64(delivered), "delivered"),
		deliveryCounts.Sample(float64(failed), "failed"),
		deliveryCounts.Sample(float64(cancelled), "cancelled"),
		oldestPendingAge.Sample(age),
	}
}
