package observability

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// Management serves the operator-facing health surface: the cached readiness
// snapshot plus the paged provider-health listing. Every response is
// metadata-only.
type Management struct {
	Access *access.Server
	Cache  *Cache
	Pool   database.Queryer
	// Fleet reads and resets the circuit, cooldown, and probe state gateways
	// share; nil when no shared state is configured.
	Fleet FleetHealth
}

// FleetHealth reads and clears the provider health the gateway fleet shares.
type FleetHealth interface {
	Circuits(ctx context.Context, now time.Time) (map[string]time.Time, error)
	Probes(ctx context.Context) (map[string]fleet.ProbeResult, error)
	PublishCircuit(ctx context.Context, providerID string, until time.Time) error
	ClearProviderCooldowns(ctx context.Context, providerID string, now time.Time) error
}

// Register mounts the health routes on the management surface.
func (m *Management) Register(mux *http.ServeMux) {
	m.Access.Route(mux, "GET /api/v1/health/ready", m.ready)
	m.Access.Route(mux, "GET /api/v1/provider-health", m.providerHealth)
	m.Access.Route(mux, "POST /api/v1/provider-health/{provider_id}/reset-circuit", m.resetProviderCircuit)
}

func (m *Management) ready(_ *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	health, err := readyHealth(m.Cache.readinessSnapshot(), time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(healthResponse(health)), nil
}

func (m *Management) providerHealth(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	query := r.URL.Query()
	window := 15
	if raw := query.Get("window_minutes"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1440 {
			return httpkit.Reply{}, problem.Invalid("window_minutes", "Use a whole number of minutes between 1 and 1440.")
		}
		window = parsed
	}
	pagination, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	page, err := readProviderHealth(r.Context(), m.Pool, providerHealthQuery{
		WindowMinutes: window,
		Before:        &pagination.Before,
		Limit:         pagination.Limit,
		AllProjects:   p.AllProjects,
		Projects:      p.ProjectIDs(),
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	shared, circuits, probes := m.fleet(r.Context())
	items := make([]contract.ProviderHealthItem, len(page.Items))
	for i, record := range page.Items {
		items[i] = providerHealthItem(&record)
		if until, open := circuits[record.ProviderID.String()]; open {
			items[i].CircuitOpenUntil = nullable.NewNullableWithValue(until.UTC())
			if record.Status != statusDisabled {
				items[i].Status = string(statusUnavailable)
			}
		}
		if probe, ok := probes[record.ProviderID.String()]; ok {
			items[i].ActiveProbe = nullable.NewNullableWithValue(probeResult(probe))
		}
	}
	response := contract.ProviderHealthResponse{
		Items:         items,
		WindowMinutes: int32(window),
		SharedState:   shared,
	}
	if page.NextCursor != nil {
		response.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(*page.NextCursor)))
	}
	return httpkit.OK(response), nil
}

func (m *Management) resetProviderCircuit(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	providerID, err := httpkit.IDParam(r, "provider_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var projectID *string
	err = m.Pool.QueryRow(r.Context(), `SELECT project_id::text FROM olp.providers WHERE id = $1`, providerID).Scan(&projectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return httpkit.Reply{}, problem.NotFound
		}
		return httpkit.Reply{}, err
	}
	if err := p.Project(projectID, authz.Change); err != nil {
		return httpkit.Reply{}, err
	}
	if m.Fleet == nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "fleet_health_unavailable", "Shared fleet health state is not configured.")
	}
	ctx, cancel := context.WithTimeout(r.Context(), fleetReadTimeout)
	defer cancel()
	if err := m.Fleet.PublishCircuit(ctx, providerID, time.Time{}); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "fleet_health_unavailable", "Shared fleet health state is unavailable.")
	}
	if err := m.Fleet.ClearProviderCooldowns(ctx, providerID, time.Now()); err != nil {
		return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "fleet_health_unavailable", "Shared fleet health state is unavailable.")
	}
	return httpkit.OK(contract.ProviderCircuitResetResponse{
		ProviderId: uuid.MustParse(providerID),
		Reset:      true,
	}), nil
}

// fleet reads the shared circuits and probe results. An unreadable store
// leaves every item without them rather than failing the listing.
func (m *Management) fleet(ctx context.Context) (contract.ProviderHealthResponseSharedState, map[string]time.Time, map[string]fleet.ProbeResult) {
	if m.Fleet == nil {
		return contract.ProviderHealthResponseSharedStateUnconfigured, nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, fleetReadTimeout)
	defer cancel()
	circuits, err := m.Fleet.Circuits(ctx, time.Now())
	if err != nil {
		return contract.ProviderHealthResponseSharedStateUnavailable, nil, nil
	}
	probes, err := m.Fleet.Probes(ctx)
	if err != nil {
		return contract.ProviderHealthResponseSharedStateUnavailable, nil, nil
	}
	return contract.ProviderHealthResponseSharedStateCurrent, circuits, probes
}

// fleetReadTimeout bounds the shared-state reads of one listing.
const fleetReadTimeout = time.Second

func probeResult(probe fleet.ProbeResult) contract.ProviderProbeResult {
	result := contract.ProviderProbeResult{
		Status:     contract.ProviderProbeResultStatus(probe.Status),
		Model:      probe.Model,
		ObservedAt: probe.ObservedAt.UTC(),
		LatencyMs:  probe.LatencyMS,
	}
	if probe.Class != "" {
		result.Class = nullable.NewNullableWithValue(probe.Class)
	} else {
		result.Class = nullable.NewNullNullable[string]()
	}
	return result
}

// providerHealthItem renders one record in the management wire shape.
func providerHealthItem(record *providerHealthRecord) contract.ProviderHealthItem {
	item := contract.ProviderHealthItem{
		ProviderId:          record.ProviderID,
		ProviderName:        record.ProviderName,
		ProviderKind:        contract.ProviderKind(record.ProviderKind),
		ProviderState:       record.ProviderState,
		Status:              string(record.Status),
		AttemptCount:        record.AttemptCount,
		SuccessCount:        record.SuccessCount,
		RateLimitCount:      record.RateLimitCount,
		ServerErrorCount:    record.ServerErrorCount,
		TransportErrorCount: record.TransportErrorCount,
		CircuitOpenUntil:    nullable.NewNullNullable[time.Time](),
		ActiveProbe:         nullable.NewNullNullable[contract.ProviderProbeResult](),
	}
	if record.AverageLatencyMs != nil {
		item.AverageLatencyMs = nullable.NewNullableWithValue(*record.AverageLatencyMs)
	}
	if record.LastAttemptAt != nil {
		item.LastAttemptAt = nullable.NewNullableWithValue(record.LastAttemptAt.UTC())
	}
	if record.LastProbeAt != nil {
		item.LastProbeAt = nullable.NewNullableWithValue(record.LastProbeAt.UTC())
	}
	if record.LastProbeDetail != nil {
		item.LastProbeDetail = nullable.NewNullableWithValue(*record.LastProbeDetail)
	}
	if record.LastProbeStatus != nil {
		item.LastProbeStatus = nullable.NewNullableWithValue(*record.LastProbeStatus)
	}
	return item
}

func healthResponse(h *health) contract.HealthResponse {
	// Unlike the optional progress timestamps, cost_gap_until is required
	// even when there is no known window end.
	var gapUntil *time.Time
	if h.CostGapUntil != nil {
		gapUntil = new(h.CostGapUntil.UTC())
	}
	return contract.HealthResponse{
		CostAdmission:                          contract.HealthResponseCostAdmission(h.CostAdmission),
		CostGapWindow:                          httpkit.Nullable(h.CostGapWindow),
		CostGapUntil:                           httpkit.Nullable(gapUntil),
		Status:                                 string(h.Status),
		Generation:                             httpkit.Nullable(h.Generation),
		Database:                               string(h.Database),
		Limits:                                 string(h.Limits),
		AsynchronousPlane:                      string(h.AsynchronousPlane),
		AsynchronousPlaneCurrent:               h.AsynchronousPlaneCurrent,
		AsynchronousPlaneDrained:               h.AsynchronousPlaneDrained,
		AsynchronousPlaneLastProgressAt:        nullableTime(h.AsynchronousPlaneLastProgressAt),
		WorkerTasksStale:                       httpkit.Nullable(h.WorkerTasksStale),
		WorkerTasksUnknown:                     httpkit.Nullable(h.WorkerTasksUnknown),
		RequestMetadataComplete:                h.RequestMetadataComplete,
		RequestMetadataConsumer:                h.RequestMetadataConsumer,
		RequestMetadataConsumerPendingEvents:   httpkit.Nullable(h.RequestMetadataConsumerPendingEvents),
		RequestMetadataConsumerLagEvents:       httpkit.Nullable(h.RequestMetadataConsumerLagEvents),
		RequestMetadataConsumerOldestPendingAt: nullableTime(h.RequestMetadataConsumerOldestPendingAt),
		RequestMetadataConsumerOldestPendingAgeSeconds:  valueOrOmitted(h.RequestMetadataConsumerOldestPendingAgeSec),
		RequestMetadataConsumerCheckedAt:                nullableTime(h.RequestMetadataConsumerCheckedAt),
		RequestMetadataConsumerHeartbeatAgeSeconds:      valueOrOmitted(h.RequestMetadataConsumerHeartbeatAgeSeconds),
		RequestMetadataReclaimedEventsTotal:             httpkit.Nullable(h.RequestMetadataReclaimedEventsTotal),
		RequestMetadataRecoveredEventsTotal:             httpkit.Nullable(h.RequestMetadataRecoveredEventsTotal),
		RequestMetadataDuplicatePersistenceTotal:        httpkit.Nullable(h.RequestMetadataDuplicatePersistenceTotal),
		RequestMetadataGatewayOpenEpochs:                httpkit.Nullable(h.RequestMetadataGatewayOpenEpochs),
		RequestMetadataGatewayUnresolvedEpochs:          httpkit.Nullable(h.RequestMetadataGatewayUnresolvedEpochs),
		RequestMetadataGatewayUnresolvedEventLowerBound: httpkit.Nullable(h.RequestMetadataGatewayUnresolvedLowerBound),
		RequestMetadataHistoricalUncertainGaps:          httpkit.Nullable(h.RequestMetadataHistoricalUncertainGaps),
		MediaReconciliation:                             string(h.MediaReconciliation),
		MediaReconciliationPending:                      httpkit.Nullable(h.MediaReconciliationPending),
		MediaReconciliationStale:                        httpkit.Nullable(h.MediaReconciliationStale),
		MediaReconciliationFailed:                       httpkit.Nullable(h.MediaReconciliationFailed),
		MediaReconciliationGapsTotal:                    h.MediaReconciliationGapsTotal,
		MediaSpoolUsedBytes:                             valueOrOmitted(h.MediaSpoolUsedBytes),
		MediaSpoolCapacityBytes:                         valueOrOmitted(h.MediaSpoolCapacityBytes),
	}
}

func valueOrOmitted[T any](value *T) nullable.Nullable[T] {
	if value == nil {
		return nil
	}
	return nullable.NewNullableWithValue(*value)
}

func nullableTime(value *time.Time) nullable.Nullable[time.Time] {
	if value == nil {
		return nil
	}
	return nullable.NewNullableWithValue(value.UTC())
}
