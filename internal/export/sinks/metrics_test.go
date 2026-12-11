package sinks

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

type metricQueryer struct{ database.Queryer }

type metricRows struct {
	pgx.Rows
	row int
}

func (metricQueryer) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &metricRows{}, nil
}
func (*metricRows) Close()     {}
func (*metricRows) Err() error { return nil }
func (r *metricRows) Next() bool {
	r.row++
	return r.row <= 2
}
func (r *metricRows) Scan(dest ...any) error {
	enabled := r.row == 1
	*dest[1].(*bool) = enabled
	if enabled {
		*dest[0].(*string) = "running"
		*dest[2].(*int64) = 3
		*dest[3].(*float64) = 7.5
	} else {
		*dest[0].(*string) = "paused"
	}
	*dest[4].(*int64) = int64(r.row)
	*dest[5].(*int64) = 4
	*dest[6].(*int64) = 5
	return nil
}

func TestManagedSinkMetrics(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metric.Collector(func() []prometheus.Metric { return Metrics(t.Context(), metricQueryer{}) }))
	if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
		t.Fatalf("lint problems %v, error %v", problems, err)
	}
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_managed_export_pending Managed export deliveries awaiting delivery per sink.
# TYPE olp_managed_export_pending gauge
olp_managed_export_pending{sink="running"} 3
olp_managed_export_pending{sink="paused"} 0
# HELP olp_managed_export_lag_seconds Age of the oldest pending managed export delivery per enabled sink.
# TYPE olp_managed_export_lag_seconds gauge
olp_managed_export_lag_seconds{sink="running"} 7.5
# HELP olp_managed_export_deliveries_total Managed export delivery outcomes per sink.
# TYPE olp_managed_export_deliveries_total counter
olp_managed_export_deliveries_total{outcome="delivered",sink="running"} 1
olp_managed_export_deliveries_total{outcome="failed",sink="running"} 4
olp_managed_export_deliveries_total{outcome="expired",sink="running"} 5
olp_managed_export_deliveries_total{outcome="delivered",sink="paused"} 2
olp_managed_export_deliveries_total{outcome="failed",sink="paused"} 4
olp_managed_export_deliveries_total{outcome="expired",sink="paused"} 5
`)); err != nil {
		t.Fatal(err)
	}
	if got := Metrics(t.Context(), nil); len(got) != 0 {
		t.Fatalf("nil pool returned %d samples", len(got))
	}
}
