package admin

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type ToolCall struct {
	IdentityDecisions  []accounting.IdentityDecision `json:"identity_decisions"`
	ID                 string                        `json:"id"`
	DispatchID         string                        `json:"dispatch_id"`
	APIKeyID           string                        `json:"api_key_id"`
	ProjectID          string                        `json:"project_id"`
	ToolsetID          string                        `json:"toolset_id"`
	ToolsetRevisionID  string                        `json:"toolset_revision_id"`
	ServerID           string                        `json:"server_id"`
	ServerName         string                        `json:"server_name"`
	ServerRevisionID   string                        `json:"server_revision_id"`
	ToolAlias          string                        `json:"tool_alias"`
	InputDigest        string                        `json:"input_digest"`
	ResultDigest       *string                       `json:"result_digest"`
	Status             accounting.Status             `json:"status"`
	IsError            bool                          `json:"is_error"`
	StartedAt          time.Time                     `json:"started_at"`
	CompletedAt        *time.Time                    `json:"completed_at"`
	DurationMS         *int64                        `json:"duration_ms"`
	CreatedAt          time.Time                     `json:"created_at"`
	CallDigest         *string                       `json:"call_digest"`
	DebitState         debits.State                  `json:"debit_state"`
	CostBound          string                        `json:"cost_bound"`
	ChargeBound        string                        `json:"charge_bound"`
	ObservedCost       string                        `json:"observed_cost"`
	ObservedCharge     string                        `json:"observed_charge"`
	RemainingCost      string                        `json:"remaining_cost"`
	RemainingCharge    string                        `json:"remaining_charge"`
	UnitPrice          *string                       `json:"unit_price"`
	PricingState       accounting.PricingState       `json:"pricing_state"`
	Currency           *string                       `json:"currency"`
	GuardrailDecisions []guardrail.Evidence          `json:"guardrail_decisions"`
}

const toolCallColumns = "c.id::text,c.dispatch_id::text,c.api_key_id::text,c.project_id::text,c.toolset_id::text,c.toolset_revision_id::text,c.server_id::text,COALESCE(s.name,''),c.server_revision_id::text,c.tool_alias,c.input_digest,c.result_digest,c.status,c.is_error,c.started_at,c.completed_at,c.created_at,c.call_digest,d.state,d.cost_bound::text,d.charge_bound::text,d.observed_cost::text,d.observed_charge::text,(CASE WHEN d.closed_at IS NOT NULL THEN 0 ELSE GREATEST(0,d.cost_bound-d.observed_cost) END)::text,(CASE WHEN d.closed_at IS NOT NULL THEN 0 ELSE GREATEST(0,d.charge_bound-d.observed_charge) END)::text,c.unit_price::text,c.pricing_state,c.currency,c.guardrail_decisions,c.identity_decisions"

const toolCallFrom = " FROM olp.mcp_tool_calls c JOIN olp.execution_debits d ON d.id=c.dispatch_id LEFT JOIN olp.mcp_servers s ON s.id=c.server_id"

type toolCallRow interface {
	Scan(dest ...any) error
}

func computeDurationMS(startedAt time.Time, completedAt *time.Time) *int64 {
	if completedAt == nil {
		return nil
	}
	ms := max(int64(math.Round(float64(completedAt.Sub(startedAt))/float64(time.Millisecond))), int64(0))
	return &ms
}

func scanToolCall(row toolCallRow) (ToolCall, error) {
	var call ToolCall
	err := row.Scan(&call.ID, &call.DispatchID, &call.APIKeyID, &call.ProjectID, &call.ToolsetID, &call.ToolsetRevisionID, &call.ServerID, &call.ServerName, &call.ServerRevisionID, &call.ToolAlias, &call.InputDigest, &call.ResultDigest, &call.Status, &call.IsError, &call.StartedAt, &call.CompletedAt, &call.CreatedAt, &call.CallDigest, &call.DebitState, &call.CostBound, &call.ChargeBound, &call.ObservedCost, &call.ObservedCharge, &call.RemainingCost, &call.RemainingCharge, &call.UnitPrice, &call.PricingState, &call.Currency, &call.GuardrailDecisions, &call.IdentityDecisions)
	if call.GuardrailDecisions == nil {
		call.GuardrailDecisions = []guardrail.Evidence{}
	}
	if call.IdentityDecisions == nil {
		call.IdentityDecisions = []accounting.IdentityDecision{}
	}
	call.DurationMS = computeDurationMS(call.StartedAt, call.CompletedAt)
	return call, err
}

func loadToolCall(ctx context.Context, q database.Queryer, id string) (ToolCall, error) {
	return scanToolCall(q.QueryRow(ctx, "SELECT "+toolCallColumns+toolCallFrom+" WHERE c.id=$1", id))
}

func loadToolCallForUpdate(ctx context.Context, tx pgx.Tx, id string) (ToolCall, error) {
	return scanToolCall(tx.QueryRow(ctx, "SELECT "+toolCallColumns+toolCallFrom+" WHERE c.id=$1 FOR UPDATE OF c", id))
}

type toolCallFilter struct {
	principal     authz.Principal
	page          database.Pagination
	apiKey        string
	toolset       string
	project       string
	server        string
	toolAlias     string
	status        string
	isError       *bool
	startedAfter  *time.Time
	startedBefore *time.Time
}

func listToolCalls(ctx context.Context, q database.Queryer, filter toolCallFilter) ([]ToolCall, error) {
	rows, err := q.Query(ctx, "SELECT "+toolCallColumns+toolCallFrom+
		" WHERE c.id<$1"+
		" AND ($2 OR c.project_id=ANY($3::uuid[]))"+
		" AND ($4='' OR c.api_key_id=$4::uuid)"+
		" AND ($5='' OR c.toolset_id=$5::uuid)"+
		" AND ($6='' OR c.project_id=$6::uuid)"+
		" AND ($7='' OR c.server_id=$7::uuid)"+
		" AND ($8='' OR c.tool_alias=$8)"+
		" AND ($9='' OR c.status=$9)"+
		" AND ($10::boolean IS NULL OR c.is_error=$10)"+
		" AND ($11::timestamptz IS NULL OR c.started_at>=$11)"+
		" AND ($12::timestamptz IS NULL OR c.started_at<$12)"+
		" ORDER BY c.id DESC LIMIT $13",
		filter.page.Before,
		filter.principal.AllProjects,
		filter.principal.ProjectIDs(),
		filter.apiKey,
		filter.toolset,
		filter.project,
		filter.server,
		filter.toolAlias,
		filter.status,
		filter.isError,
		filter.startedAfter,
		filter.startedBefore,
		filter.page.Limit+1,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ToolCall, error) { return scanToolCall(row) })
}

func storedResolutionEvidence(ctx context.Context, q database.Queryer, call ToolCall) ([]byte, bool, error) {
	var evidence []byte
	var err error
	switch call.Status {
	case accounting.StatusSettled:
		err = q.QueryRow(ctx, `SELECT evidence_digest FROM olp.execution_debit_results WHERE dispatch_id=$1 AND final ORDER BY created_at DESC LIMIT 1`, call.DispatchID).Scan(&evidence)
	case accounting.StatusNotAccepted:
		err = q.QueryRow(ctx, `SELECT evidence_digest FROM olp.execution_debit_resolutions WHERE dispatch_id=$1`, call.DispatchID).Scan(&evidence)
	default:
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return evidence, true, nil
}

func markResolved(ctx context.Context, tx pgx.Tx, id string, status accounting.Status) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE olp.mcp_tool_calls SET status=$2 WHERE id=$1 AND status='outcome_unknown'`, id, string(status))
	return tag.RowsAffected() == 1, err
}
