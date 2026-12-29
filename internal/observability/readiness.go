package observability

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/worker"
	"github.com/tyk-swe/olp/internal/usage/completeness"
)

// Sources are what the readiness and metrics collectors probe. A nil source
// means that plane is not configured in this process, which is reported as
// absence rather than failure.
type Sources struct {
	Region        string
	Store         store
	ServesGateway bool
	Runtime       runtimeSource
	Limiter       pinger
	Gateway       gatewayCounters
	Emitter       metadataBuffer
	Spool         spool
	Media         mediaJobs
	MediaGaps     *atomic.Uint64
	Loss          lossCounters
	Export        func(context.Context) []prometheus.Metric
}

type store interface {
	database.Queryer
	pinger
}

type mediaJobs interface {
	Summary(ctx context.Context, now time.Time) (jobs.Summary, error)
}

type pinger interface {
	Ping(context.Context) error
}

type runtimeSource interface {
	Probe() RuntimeProbe
	HasHardLimits() bool
}

type gatewayCounters interface {
	OpenCircuits() int64
	ShadowCounts() (mirrored, dropped int64)
	LimiterCounts() (failOpen, daily, weekly, monthly int64)
	BudgetThrottleCounts() (daily, weekly, monthly, total int64)
}

type metadataBuffer interface {
	Snapshot() completeness.Snapshot
}

type spool interface {
	CapacityBytes() int64
	UsedBytes() int64
}

type lossCounters interface {
	Totals() (events, dropped, abandoned int64)
}

// RuntimeProbe is the pinned-runtime picture readiness needs.
type RuntimeProbe struct {
	Generation     *int64
	AuthorityStale bool
	// AllTransports is false when a pinned provider has no transport.
	AllTransports bool
}

func (s *Sources) runtimeProbe() RuntimeProbe {
	if s.Runtime == nil {
		return RuntimeProbe{}
	}
	return s.Runtime.Probe()
}

func (s *Sources) limiter(ctx context.Context) (configured, healthy bool) {
	if s.Limiter == nil {
		return false, false
	}
	return true, s.Limiter.Ping(ctx) == nil
}

func (s *Sources) mediaGaps() int64 {
	if s.MediaGaps == nil {
		return 0
	}
	return int64(s.MediaGaps.Load())
}

func (s *Sources) localMetadataComplete() bool {
	return !s.ServesGateway || s.Emitter == nil || s.Emitter.Snapshot().Complete()
}

type status string

const (
	statusOK             status = "ok"
	statusDegraded       status = "degraded"
	statusHealthy        status = "healthy"
	statusBacklogged     status = "backlogged"
	statusStale          status = "stale"
	statusUnknown        status = "unknown"
	statusUnavailable    status = "unavailable"
	statusUnavailableLKG status = "unavailable_lkg"
	statusNotConfigured  status = "not_configured"
	statusNotChecked     status = "not_checked"
	statusDisabled       status = "disabled"
)

type health struct {
	Status             status `json:"status"`
	Generation         *int64 `json:"generation"`
	ProviderTransports status `json:"provider_transports,omitempty"`
	Database           status `json:"database"`
	Limits             status `json:"limits"`
	asynchronousPlaneHealth
	requestMetadataHealth
	mediaHealthSnapshot
}

type asynchronousPlaneHealth struct {
	AsynchronousPlane               status     `json:"asynchronous_plane"`
	AsynchronousPlaneCurrent        bool       `json:"asynchronous_plane_current"`
	AsynchronousPlaneDrained        bool       `json:"asynchronous_plane_drained"`
	AsynchronousPlaneLastProgressAt *time.Time `json:"asynchronous_plane_last_progress_at,omitempty"`
	WorkerTasksStale                *int64     `json:"worker_tasks_stale"`
	WorkerTasksUnknown              *int64     `json:"worker_tasks_unknown"`
}

type requestMetadataHealth struct {
	CostAdmission                              string     `json:"cost_admission"`
	CostGapWindow                              *string    `json:"cost_gap_window"`
	CostGapUntil                               *time.Time `json:"cost_gap_until"`
	RequestMetadataComplete                    bool       `json:"request_metadata_complete"`
	RequestMetadataConsumer                    string     `json:"request_metadata_consumer"`
	RequestMetadataConsumerPendingEvents       *int64     `json:"request_metadata_consumer_pending_events"`
	RequestMetadataConsumerLagEvents           *int64     `json:"request_metadata_consumer_lag_events"`
	RequestMetadataConsumerOldestPendingAt     *time.Time `json:"request_metadata_consumer_oldest_pending_at,omitempty"`
	RequestMetadataConsumerOldestPendingAgeSec *int64     `json:"request_metadata_consumer_oldest_pending_age_seconds,omitempty"`
	RequestMetadataConsumerCheckedAt           *time.Time `json:"request_metadata_consumer_checked_at,omitempty"`
	RequestMetadataConsumerHeartbeatAgeSeconds *int64     `json:"request_metadata_consumer_heartbeat_age_seconds,omitempty"`
	RequestMetadataReclaimedEventsTotal        *int64     `json:"request_metadata_reclaimed_events_total"`
	RequestMetadataRecoveredEventsTotal        *int64     `json:"request_metadata_recovered_events_total"`
	RequestMetadataDuplicatePersistenceTotal   *int64     `json:"request_metadata_duplicate_persistence_total"`
	RequestMetadataGatewayOpenEpochs           *int64     `json:"request_metadata_gateway_open_epochs"`
	RequestMetadataGatewayUnresolvedEpochs     *int64     `json:"request_metadata_gateway_unresolved_epochs"`
	RequestMetadataHistoricalUncertainGaps     *int64     `json:"request_metadata_historical_uncertain_gaps"`
	RequestMetadataGatewayUnresolvedLowerBound *int64     `json:"request_metadata_gateway_unresolved_event_lower_bound"`
}

type mediaHealthSnapshot struct {
	MediaReconciliation          status `json:"media_reconciliation"`
	MediaReconciliationPending   *int64 `json:"media_reconciliation_pending"`
	MediaReconciliationStale     *int64 `json:"media_reconciliation_stale"`
	MediaReconciliationFailed    *int64 `json:"media_reconciliation_failed"`
	MediaReconciliationGapsTotal int64  `json:"media_reconciliation_gaps_total"`
	MediaSpoolUsedBytes          *int64 `json:"media_spool_used_bytes,omitempty"`
	MediaSpoolCapacityBytes      *int64 `json:"media_spool_capacity_bytes,omitempty"`
}

// liveHealth is the liveness response: every dependency unchecked.
func liveHealth() health {
	return health{
		Status:                  statusOK,
		Database:                statusNotChecked,
		Limits:                  statusNotChecked,
		asynchronousPlaneHealth: asynchronousPlaneHealth{AsynchronousPlane: statusNotChecked},
		requestMetadataHealth:   requestMetadataHealth{RequestMetadataComplete: true, RequestMetadataConsumer: string(statusNotChecked)},
		mediaHealthSnapshot:     mediaHealthSnapshot{MediaReconciliation: statusNotChecked},
	}
}

func collectReadiness(ctx context.Context, s *Sources, evidence diagnostics) (*health, error) {
	runtime := s.runtimeProbe()
	if err := gatewayReady(s.ServesGateway, runtime); err != nil {
		return nil, err
	}
	db := statusOK
	if err := s.Store.Ping(ctx); err != nil {
		if !s.ServesGateway {
			return nil, errors.New("database_unavailable")
		}
		db = statusUnavailableLKG
	}
	configured, healthy := s.limiter(ctx)
	return s.health(runtime, db, configured, healthy, evidence), nil
}

func (s *Sources) health(runtime RuntimeProbe, db status, configured, healthy bool, evidence diagnostics) *health {
	if db != statusOK {
		evidence = diagnostics{}
	}
	gaps := s.mediaGaps()
	plane := asynchronousPlane(evidence.tasks, expectedTasks(configured), evidence.consumer)
	metadata := requestMetadata(evidence, time.Now(), s.localMetadataComplete(), configured)
	degradedLimits := s.ServesGateway && s.Runtime.HasHardLimits() && !healthy
	degradedMedia := mediaDegraded(evidence.media, gaps)
	state := statusOK
	transports := statusNotConfigured
	if s.ServesGateway {
		transports = statusOK
		if !runtime.AllTransports {
			transports = statusDegraded
		}
	}
	if transports == statusDegraded || degradedLimits || degradedMedia || !metadata.RequestMetadataComplete || plane.AsynchronousPlane != statusHealthy || !evidence.complete() {
		state = statusDegraded
	}
	return &health{
		ProviderTransports: transports, Status: state, Generation: runtime.Generation, Database: db, Limits: limitsStatus(configured, healthy),
		asynchronousPlaneHealth: plane, requestMetadataHealth: metadata,
		mediaHealthSnapshot: mediaHealth(evidence.media, gaps, degradedMedia, s.Spool),
	}
}

func gatewayReady(servesGateway bool, runtime RuntimeProbe) error {
	switch {
	case !servesGateway:
		return nil
	case runtime.Generation == nil:
		return errors.New("runtime_generation_unavailable")
	case runtime.AuthorityStale:
		return errors.New("api_key_authority_stale")
	default:
		return nil
	}
}

func limitsStatus(configured, healthy bool) status {
	switch {
	case !configured:
		return statusNotConfigured
	case healthy:
		return statusOK
	default:
		return statusUnavailable
	}
}

func mediaDegraded(summary *jobs.Summary, gaps int64) bool {
	return (summary != nil && (summary.Stale > 0 || summary.Failed > 0)) || gaps > 0
}

type diagnostics struct {
	budget   *completeness.BudgetHealth
	media    *jobs.Summary
	consumer *completeness.ConsumerStatus
	epochs   *epochHealth
	tasks    *workerTaskHealth
	counters *workerRecoveryCounters
}

func (d diagnostics) complete() bool {
	return d.media != nil && d.consumer != nil && d.epochs != nil && d.tasks != nil && d.counters != nil
}

func diagnostic[T any](ctx context.Context, read func(context.Context) (T, error)) *T {
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	value, err := read(probe)
	if err != nil {
		return nil
	}
	return &value
}

func collectDiagnostics(ctx context.Context, s *Sources) diagnostics {
	now := time.Now()
	return diagnostics{
		budget: diagnostic(ctx, func(ctx context.Context) (completeness.BudgetHealth, error) {
			if s.Limiter == nil {
				return completeness.BudgetHealth{Status: "not_configured"}, nil
			}
			return completeness.ReadBudgetHealth(ctx, s.Store, s.Emitter)
		}),
		media: diagnostic(ctx, func(ctx context.Context) (jobs.Summary, error) {
			return s.Media.Summary(ctx, now)
		}),
		consumer: diagnostic(ctx, func(ctx context.Context) (completeness.ConsumerStatus, error) {
			return completeness.ReadConsumerStatus(ctx, s.Store, now)
		}),
		epochs: diagnostic(ctx, func(ctx context.Context) (epochHealth, error) {
			return readEpochHealth(ctx, s.Store)
		}),
		tasks: diagnostic(ctx, func(ctx context.Context) (workerTaskHealth, error) {
			return readRegionalWorkerTaskHealth(ctx, s.Store, s.Region)
		}),
		counters: diagnostic(ctx, func(ctx context.Context) (workerRecoveryCounters, error) {
			return readWorkerRecoveryCounters(ctx, s.Store)
		}),
	}
}

// expectedTasks lists the worker responsibilities this process must see live.
func expectedTasks(limiterConfigured bool) []worker.Task {
	if limiterConfigured {
		return worker.Tasks[:]
	}
	return slices.Collect(func(yield func(worker.Task) bool) {
		for _, task := range worker.Tasks {
			if !task.Regional() && !yield(task) {
				return
			}
		}
	})
}

func asynchronousPlane(tasks *workerTaskHealth, expected []worker.Task, consumer *completeness.ConsumerStatus) asynchronousPlaneHealth {
	expectsConsumer := slices.Contains(expected, worker.TaskRequestMetadataConsumer)
	drained := !expectsConsumer || (consumer != nil && consumer.State != completeness.ConsumerUnknown && consumer.PendingEvents == 0 && consumer.LagEvents == 0)
	if tasks == nil {
		return asynchronousPlaneHealth{AsynchronousPlane: statusUnknown, AsynchronousPlaneDrained: drained}
	}
	current := tasks.Count(expected, taskHealthy) == int64(len(expected)) &&
		(!expectsConsumer || consumer != nil && (consumer.State == completeness.ConsumerHealthy || consumer.State == completeness.ConsumerBacklogged))
	unknown := tasks.Count(expected, taskUnknown)
	state := statusStale
	switch {
	case current && drained:
		state = statusHealthy
	case current:
		state = statusBacklogged
	case unknown > 0 || expectsConsumer && (consumer == nil || consumer.State == completeness.ConsumerUnknown):
		state = statusUnknown
	}
	return asynchronousPlaneHealth{
		AsynchronousPlane:               state,
		AsynchronousPlaneCurrent:        current,
		AsynchronousPlaneDrained:        drained,
		AsynchronousPlaneLastProgressAt: tasks.LastProgressFor(expected),
		WorkerTasksStale:                new(tasks.Count(expected, taskStale)),
		WorkerTasksUnknown:              &unknown,
	}
}

func requestMetadata(store diagnostics, now time.Time, localComplete, expectsConsumer bool) requestMetadataHealth {
	consumer, epochs := store.consumer, store.epochs
	health := requestMetadataHealth{
		RequestMetadataComplete: localComplete && consumer != nil && (!expectsConsumer || consumer.Complete()) && epochs != nil && epochs.UnresolvedEpochs == 0,
		RequestMetadataConsumer: string(completeness.ConsumerUnknown),
	}
	health.CostAdmission = "unknown"
	if h := store.budget; h != nil {
		health.CostAdmission, health.CostGapWindow, health.CostGapUntil = h.Status, h.Window, h.Until
	}
	if expectsConsumer && health.CostAdmission != "ready" {
		health.RequestMetadataComplete = false
	}
	if epochs != nil {
		health.RequestMetadataGatewayOpenEpochs = &epochs.OpenEpochs
		health.RequestMetadataGatewayUnresolvedEpochs = &epochs.UnresolvedEpochs
		health.RequestMetadataHistoricalUncertainGaps = &epochs.HistoricalUncertainGaps
		health.RequestMetadataGatewayUnresolvedLowerBound = &epochs.UnresolvedEventLowerBound
	}
	if consumer != nil {
		health.RequestMetadataConsumer = string(consumer.State)
		health.RequestMetadataConsumerPendingEvents = &consumer.PendingEvents
		health.RequestMetadataConsumerLagEvents = &consumer.LagEvents
		health.RequestMetadataConsumerOldestPendingAt = consumer.OldestPendingAt
		health.RequestMetadataConsumerCheckedAt = consumer.CheckedAt
		health.RequestMetadataConsumerHeartbeatAgeSeconds = consumer.HeartbeatAgeSeconds
		if consumer.OldestPendingAt != nil {
			health.RequestMetadataConsumerOldestPendingAgeSec = new(max(int64(now.Sub(*consumer.OldestPendingAt)/time.Second), 0))
		}
	}
	if counters := store.counters; counters != nil {
		health.RequestMetadataReclaimedEventsTotal = &counters.RequestMetadataReclaimed
		health.RequestMetadataRecoveredEventsTotal = &counters.RequestMetadataRecovered
		health.RequestMetadataDuplicatePersistenceTotal = &counters.RequestMetadataDuplicates
	}
	return health
}

func mediaHealth(summary *jobs.Summary, gaps int64, degraded bool, spool spool) mediaHealthSnapshot {
	health := mediaHealthSnapshot{MediaReconciliation: statusUnknown, MediaReconciliationGapsTotal: gaps}
	if summary != nil {
		health.MediaReconciliation = statusOK
		if degraded {
			health.MediaReconciliation = statusDegraded
		}
		health.MediaReconciliationPending = &summary.Pending
		health.MediaReconciliationStale = &summary.Stale
		health.MediaReconciliationFailed = &summary.Failed
	}
	if spool != nil {
		capacity, used := spool.CapacityBytes(), spool.UsedBytes()
		health.MediaSpoolCapacityBytes, health.MediaSpoolUsedBytes = &capacity, &used
	}
	return health
}
