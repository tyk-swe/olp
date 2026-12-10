package notifications

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/metric"
)

type metricQueryer struct {
	database.Queryer
	row pgx.Row
}

func (q metricQueryer) QueryRow(context.Context, string, ...any) pgx.Row { return q.row }

func TestNotificationMetrics(t *testing.T) {
	t.Parallel()
	q := metricQueryer{row: signalTestRow{int64(2), int64(8), int64(3), int64(0), 5.25}}
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metric.Collector(func() []prometheus.Metric { return Metrics(t.Context(), q) }))
	if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
		t.Fatalf("lint problems %v, error %v", problems, err)
	}
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_notification_deliveries Current notification deliveries by status.
# TYPE olp_notification_deliveries gauge
olp_notification_deliveries{status="pending"} 2
olp_notification_deliveries{status="delivered"} 8
olp_notification_deliveries{status="failed"} 3
olp_notification_deliveries{status="cancelled"} 0
# HELP olp_notification_deliveries_oldest_pending_age_seconds Age of the oldest retryable notification delivery for enabled rules and destinations.
# TYPE olp_notification_deliveries_oldest_pending_age_seconds gauge
olp_notification_deliveries_oldest_pending_age_seconds 5.25
`)); err != nil {
		t.Fatal(err)
	}
	if got := Metrics(t.Context(), nil); len(got) != 0 {
		t.Fatalf("nil pool returned %d samples", len(got))
	}
}
