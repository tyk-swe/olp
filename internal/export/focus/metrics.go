package focus

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/platform/metric"
	"github.com/tyk-swe/olp/internal/usage/retention/periods"
)

const pendingSQL = `WITH sinks AS (
 SELECT id, CASE WHEN ` + enabledSinkSQL + ` THEN
  GREATEST($1::date,` + sinkStartSQL + `)
 END AS first_day FROM olp.export_sinks
), totals AS (
 SELECT s.id, GREATEST($2::date-s.first_day+1-count(fd.charge_date),0) AS unclaimed,
  count(fd.charge_date) FILTER (WHERE fd.last_error_code IS NOT NULL OR fd.delivered_at IS NULL
   OR COALESCE(dd.version,0) IS DISTINCT FROM fd.dirty_version
   OR (s.first_day IS NOT NULL AND ` + closedProvisionalSQL + `)) AS pending
 FROM sinks s LEFT JOIN olp.focus_datasets fd ON fd.sink_id=s.id AND fd.charge_date >= $1::date
  AND (s.first_day IS NULL OR fd.charge_date BETWEEN s.first_day AND $2::date)
 LEFT JOIN olp.focus_dirty_days dd ON dd.day=fd.charge_date
 GROUP BY s.id,s.first_day
)
SELECT id::text, unclaimed+pending FROM totals WHERE unclaimed+pending>0`

var (
	pendingDatasets   = metric.Gauge("olp_focus_pending_datasets", "FOCUS datasets awaiting delivery or restatement per sink.", "sink")
	datasetDeliveries = metric.Counter("olp_focus_dataset_deliveries_total", "FOCUS dataset deliveries by sink and outcome.", "sink", "outcome")
)

func (w *Worker) Metrics(ctx context.Context) []prometheus.Metric {
	return append(w.pendingSamples(ctx), w.deliverySamples()...)
}

func (w *Worker) pendingSamples(ctx context.Context) []prometheus.Metric {
	now := w.Now()
	days, err := periods.UsageDays(ctx, w.Pool)
	if err != nil {
		return nil
	}
	rows, err := w.Pool.Query(ctx, pendingSQL, firstRetainedDay(now, days), lastEligibleDay(now))
	if err != nil {
		return nil
	}
	samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (prometheus.Metric, error) {
		var sink string
		var n int64
		err := row.Scan(&sink, &n)
		return pendingDatasets.Sample(float64(n), sink), err
	})
	if err != nil {
		return nil
	}
	return samples
}

func (w *Worker) deliverySamples() []prometheus.Metric {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(func(yield func(prometheus.Metric) bool) {
		for key, n := range w.deliveries {
			if !yield(datasetDeliveries.Sample(float64(n), key.sink, string(key.outcome))) {
				return
			}
		}
	})
}
