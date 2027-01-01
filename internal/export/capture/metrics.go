package capture

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/platform/metric"
)

type dropReason uint8

const (
	dropRedactionUnavailable dropReason = iota
	dropRedactionFailed
	dropCollectorLimit
	dropTooLarge
	dropBudgetExceeded
	dropQueueFull
	dropSpoiled
	dropEmpty
	dropStale
	dropClientOptOut
)

var reasonLabels = [...]string{
	dropRedactionUnavailable: "redaction_unavailable",
	dropRedactionFailed:      "redaction_failed",
	dropCollectorLimit:       "collector_limit",
	dropTooLarge:             "too_large",
	dropBudgetExceeded:       "budget_exceeded",
	dropQueueFull:            "queue_full",
	dropSpoiled:              "spoiled",
	dropEmpty:                "empty",
	dropStale:                "stale",
	dropClientOptOut:         "client_opt_out",
}

var (
	droppedByReasonTotal = metric.Counter("olp_capture_dropped_by_reason_total", "Payload captures dropped by reason.", "reason")
	queueDepth           = metric.Gauge("olp_capture_queue_depth", "Payload captures currently queued for delivery.")
	activeCollectors     = metric.Gauge("olp_capture_active_collectors", "Payload capture collectors currently in use.")
	queuedTotal          = metric.Counter("olp_capture_queued_total", "Payload captures accepted into the in-memory queue.")
	deliveredTotal       = metric.Counter("olp_capture_delivered_total", "Payload captures delivered to their sink.")
	droppedTotal         = metric.Counter("olp_capture_dropped_total", "Payload captures dropped by bounds, staleness, or client opt-out.")
	failedTotal          = metric.Counter("olp_capture_failed_total", "Payload capture deliveries that failed.")
	redactionFailedTotal = metric.Counter("olp_capture_redaction_failed_total", "Captures refused because redaction could not apply.")
)

func (m *Manager) Metrics() []prometheus.Metric {
	samples := []prometheus.Metric{
		queuedTotal.Sample(float64(m.queued.Load())),
		deliveredTotal.Sample(float64(m.delivered.Load())),
		droppedTotal.Sample(float64(m.dropped.Load())),
		failedTotal.Sample(float64(m.failed.Load())),
		redactionFailedTotal.Sample(float64(m.redactionFailed.Load())),
		queueDepth.Sample(float64(len(m.queue))),
		activeCollectors.Sample(float64(m.collectors.Load())),
	}
	for reason, label := range reasonLabels {
		samples = append(samples, droppedByReasonTotal.Sample(float64(m.droppedByReason[reason].Load()), label))
	}
	return samples
}
