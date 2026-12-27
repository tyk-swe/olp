package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/domain/retained"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/adminlist"
)

func (a *API) contracts(_ *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return httpkit.OK(buildContracts()), nil
}

func buildContracts() contract.ProviderResourceContractList {
	families := retained.Families()
	items := make([]contract.ProviderResourceContract, len(families))
	for i, family := range families {
		implemented := slices.ContainsFunc(family.Providers, func(provider string) bool {
			return retained.Supports(provider, family.Operation, family.Surface, "unary")
		})
		items[i] = contract.ProviderResourceContract{
			Operation:   family.Operation,
			Surface:     family.Surface,
			Kind:        family.Kind,
			Path:        family.Path,
			Methods:     ptr.NonNil(slices.Clone(family.Methods)),
			Providers:   ptr.NonNil(slices.Clone(family.Providers)),
			Implemented: implemented,
			Metered:     family.Metered,
		}
	}
	rawEndpoints := retained.Endpoints()
	endpoints := make([]contract.ProviderResourceEndpoint, len(rawEndpoints))
	for i, e := range rawEndpoints {
		endpoints[i] = contract.ProviderResourceEndpoint{
			Operation: e.Operation,
			Surface:   e.Surface,
			Kind:      e.Kind,
			Action:    e.Action,
			Method:    e.Method,
			Pattern:   e.Pattern,
			Ancestors: ptr.NonNil(slices.Clone(e.Ancestors)),
			Metered:   e.Metered,
		}
	}
	return contract.ProviderResourceContractList{
		Revision:  retained.Revision,
		Items:     items,
		Endpoints: &endpoints,
	}
}

type listQuery struct {
	adminlist.Query
	kind *string
}

func parseListQuery(r *http.Request, p authz.Principal) (listQuery, error) {
	kind, err := httpkit.OptionalEnum(r.URL.Query().Get("kind"), "kind", "Use a resource kind from the provider resource contract catalogue.", func(raw string) (string, bool) {
		return raw, contract.ProviderResourceKind(raw).Valid()
	})
	if err != nil {
		return listQuery{}, err
	}
	q, err := adminlist.ParseQuery(r, p)
	if err != nil {
		return listQuery{}, err
	}
	return listQuery{Query: q, kind: kind}, nil
}

type listRecord struct {
	uuid          uuid.UUID
	kind          string
	apiKeyID      uuid.UUID
	apiKeyName    string
	route         string
	providerID    uuid.UUID
	providerName  string
	upstreamID    string
	upstreamModel string
	state         string
	expiresAt     *time.Time
	createdAt     time.Time
	updatedAt     time.Time
	retained      *contract.RetainedSettlementStatus
	settlement    *settlementRecord
}

type settlementRecord struct {
	state            string
	expectedResults  *int64
	settledResults   int64
	uncertainResults int64
	lastErrorClass   *string
	closeAfter       time.Time
	closedAt         *time.Time
}

type providerResourceSettlement = struct {
	CloseAfter       time.Time                    `json:"close_after"`
	ClosedAt         nullable.Nullable[time.Time] `json:"closed_at"`
	ExpectedResults  nullable.Nullable[int64]     `json:"expected_results"`
	LastErrorClass   nullable.Nullable[string]    `json:"last_error_class"`
	SettledResults   int64                        `json:"settled_results"`
	State            string                       `json:"state"`
	UncertainResults int64                        `json:"uncertain_results"`
}

func (a *API) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	q, err := parseListQuery(r, p)
	if err != nil {
		return httpkit.Reply{}, err
	}
	records, next, err := a.listPage(r.Context(), q)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]contract.ProviderResourceItem, len(records))
	for i, record := range records {
		items[i] = toProviderResourceItem(record)
	}
	return httpkit.OK(contract.ProviderResourceListResponse{
		Items:      items,
		NextCursor: httpkit.Nullable(next),
	}), nil
}

func toProviderResourceItem(record listRecord) contract.ProviderResourceItem {
	item := contract.ProviderResourceItem{
		Id:                 resources.LocalID(record.kind, record.uuid),
		Kind:               contract.ProviderResourceKind(record.kind),
		ApiKeyId:           record.apiKeyID,
		ApiKeyName:         record.apiKeyName,
		Route:              record.route,
		ProviderId:         record.providerID,
		ProviderName:       record.providerName,
		UpstreamId:         record.upstreamID,
		UpstreamModel:      record.upstreamModel,
		State:              record.state,
		ExpiresAt:          httpkit.Nullable(record.expiresAt),
		CreatedAt:          record.createdAt,
		UpdatedAt:          record.updatedAt,
		RetainedSettlement: record.retained,
	}
	if record.settlement != nil {
		item.Settlement = nullable.NewNullableWithValue(providerResourceSettlement{
			State:            record.settlement.state,
			ExpectedResults:  httpkit.Nullable(record.settlement.expectedResults),
			SettledResults:   record.settlement.settledResults,
			UncertainResults: record.settlement.uncertainResults,
			LastErrorClass:   httpkit.Nullable(record.settlement.lastErrorClass),
			CloseAfter:       record.settlement.closeAfter,
			ClosedAt:         httpkit.Nullable(record.settlement.closedAt),
		})
	}
	return item
}

func (a *API) listPage(ctx context.Context, q listQuery) ([]listRecord, *string, error) {
	sqlQuery, args := listPageQuery(q)
	return adminlist.QueryPage(ctx, a.server.Pool, sqlQuery, args, q.Limit, scanListRecord, func(record listRecord) (time.Time, uuid.UUID) {
		return record.createdAt, record.uuid
	})
}

func scanListRecord(row pgx.Row) (listRecord, error) {
	var record listRecord
	var retainedRaw []byte
	var settlementID *uuid.UUID
	var settlementState, lastErrorClass *string
	var expectedResults, settledResults, uncertainResults *int64
	var closeAfter, closedAt *time.Time
	err := row.Scan(
		&record.uuid, &record.kind, &record.apiKeyID, &record.apiKeyName,
		&record.route, &record.providerID, &record.providerName, &record.upstreamID,
		&record.upstreamModel, &record.state, &record.expiresAt,
		&record.createdAt, &record.updatedAt, &settlementID, &settlementState, &expectedResults,
		&settledResults, &uncertainResults, &lastErrorClass, &closeAfter, &closedAt, &retainedRaw,
	)
	if err != nil {
		return listRecord{}, err
	}
	if len(retainedRaw) > 0 && string(retainedRaw) != "null" {
		var status contract.RetainedSettlementStatus
		if err := json.Unmarshal(retainedRaw, &status); err != nil {
			return listRecord{}, err
		}
		record.retained = &status
	}
	if settlementID != nil && settlementState != nil && closeAfter != nil {
		record.settlement = &settlementRecord{
			state:            *settlementState,
			expectedResults:  expectedResults,
			settledResults:   ptr.Value(settledResults),
			uncertainResults: ptr.Value(uncertainResults),
			lastErrorClass:   lastErrorClass,
			closeAfter:       *closeAfter,
			closedAt:         closedAt,
		}
	}
	return record, nil
}

func listPageQuery(q listQuery) (string, []any) {
	var b strings.Builder
	b.WriteString(`WITH entries AS (
		SELECT r.id, r.kind, r.api_key_id, k.name AS api_key_name, k.project_id, r.route_slug AS route,
			r.provider_id, p.name AS provider_name, r.upstream_id,
			COALESCE(r.metadata->>'upstream_model', '') AS upstream_model, r.state,
			r.expires_at, r.created_at, r.updated_at,
			bs.resource_id AS settlement_id, bs.state AS settlement_state, bs.expected_results,
			bs.settled_results, bs.uncertain_results, bs.last_error_class, bs.close_after, bs.closed_at,
			CASE WHEN rs.resource_id IS NULL THEN NULL ELSE jsonb_build_object(
				'state', rs.state, 'missing_evidence', rs.state <> 'closed',
				'remote_terminated', rs.remote_terminated, 'terminal_at', rs.terminal_at,
				'last_error', rs.last_error, 'next_observation_at', rs.poll_after,
				'models', ARRAY(SELECT jsonb_object_keys(rs.templates))
			) END AS retained_settlement
		FROM olp.provider_resources r
		JOIN olp.providers p ON p.id = r.provider_id
		JOIN olp.api_keys k ON k.id = r.api_key_id
		LEFT JOIN olp.batch_settlements bs ON bs.resource_id = r.id
		LEFT JOIN olp.retained_settlements rs ON rs.resource_id = r.id
		UNION ALL
		SELECT bs.resource_id AS id, bs.kind, bs.api_key_id, k.name AS api_key_name, k.project_id,
			bs.route_slug AS route, bs.provider_id, p.name AS provider_name,
			COALESCE(bs.upstream_id, '') AS upstream_id,
			COALESCE(bs.template->>'upstream_model', '') AS upstream_model, bs.state,
			bs.close_after AS expires_at, bs.created_at, bs.updated_at,
			bs.resource_id AS settlement_id, bs.state AS settlement_state, bs.expected_results,
			bs.settled_results, bs.uncertain_results, bs.last_error_class, bs.close_after, bs.closed_at,
			NULL::jsonb AS retained_settlement
		FROM olp.batch_settlements bs
		LEFT JOIN olp.provider_resources r ON r.id = bs.resource_id
		JOIN olp.providers p ON p.id = bs.provider_id
		JOIN olp.api_keys k ON k.id = bs.api_key_id
		WHERE r.id IS NULL AND bs.state IN ('submitting', 'submission_unknown', 'conflict', 'uncertain')
	)
	SELECT e.id, e.kind, e.api_key_id, e.api_key_name, e.route, e.provider_id, e.provider_name,
		e.upstream_id, e.upstream_model, e.state, e.expires_at, e.created_at, e.updated_at,
		e.settlement_id, e.settlement_state, e.expected_results, e.settled_results,
		e.uncertain_results, e.last_error_class, e.close_after, e.closed_at, e.retained_settlement
	FROM entries e WHERE TRUE`)

	var extra []adminlist.Predicate
	if q.kind != nil {
		extra = append(extra, adminlist.Predicate{Column: "e.kind", Value: *q.kind})
	}
	args := adminlist.AppendClauses(&b, q.Query, adminlist.Columns{
		ProjectID:  "e.project_id",
		APIKeyID:   "e.api_key_id",
		ProviderID: "e.provider_id",
		Route:      "e.route",
		State:      "e.state",
		CreatedAt:  "e.created_at",
		ID:         "e.id",
	}, extra...)
	return b.String(), args
}
