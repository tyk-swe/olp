package admin

import (
	"encoding/json"
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
)

type codeDecisionListItem struct {
	APIKeyID         string          `json:"api_key_id"`
	AttemptID        *string         `json:"attempt_id"`
	BindingID        string          `json:"binding_id"`
	ChosenAccountID  string          `json:"chosen_account_id"`
	CreatedAt        string          `json:"created_at"`
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	Reason           string          `json:"reason"`
	RecoveryEnvelope *string         `json:"recovery_envelope"`
	RecoveryOrdinal  *int32          `json:"recovery_ordinal"`
	RootID           string          `json:"root_id"`
	RouteID          string          `json:"route_id"`
	RouteRevisionID  string          `json:"route_revision_id"`
	Skipped          json.RawMessage `json:"skipped"`
}

func (a *API) codeDecisions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return List(a.server, r, p, func(item codeDecisionListItem) string { return item.ID }, `SELECT x.api_key_id::text,x.attempt_id::text,x.binding_id::text,
	x.chosen_account_id::text,to_json(x.created_at)#>>'{}',x.id::text,
	x.project_id::text,x.reason,x.recovery_envelope,
	x.recovery_ordinal,x.root_id::text,x.route_id::text,
	x.route_revision_id::text,x.skipped FROM olp.code_decisions x`,
		Match{Field: "account_id", SQL: `x.chosen_account_id=$%[1]d::uuid`},
		Match{Field: "attempt_id", SQL: `x.attempt_id=$%[1]d::uuid`},
		Match{Field: "attempt_ids", SQL: `x.attempt_id=ANY($%[1]d::uuid[])`, Many: true})
}

type codeAttemptListItem struct {
	AccountID               *string         `json:"account_id"`
	AllowanceCharge         json.RawMessage `json:"allowance_charge"`
	APIKeyID                string          `json:"api_key_id"`
	Attribution             json.RawMessage `json:"attribution"`
	BindingID               *string         `json:"binding_id"`
	BoundEvidence           *string         `json:"bound_evidence"`
	CachedTokens            *int64          `json:"cached_tokens"`
	CodexCLIIdentityEnabled bool            `json:"codex_cli_identity_enabled"`
	CreatedAt               string          `json:"created_at"`
	EndUserDigest           string          `json:"end_user_digest"`
	FinishedAt              *string         `json:"finished_at"`
	ID                      string          `json:"id"`
	InitialRecovery         bool            `json:"initial_recovery"`
	InputTokens             *int64          `json:"input_tokens"`
	Model                   string          `json:"model"`
	Nonexecution            bool            `json:"nonexecution"`
	Operation               string          `json:"operation"`
	Outcome                 *string         `json:"outcome"`
	OutcomeObservedAt       *string         `json:"outcome_observed_at"`
	OutcomeOrigin           *string         `json:"outcome_origin"`
	OutputTokens            *int64          `json:"output_tokens"`
	PaidBindingID           *string         `json:"paid_binding_id"`
	PaidMonetaryState       *string         `json:"paid_monetary_state"`
	PaidProviderID          *string         `json:"paid_provider_id"`
	PaidSlotID              *string         `json:"paid_slot_id"`
	ProjectID               string          `json:"project_id"`
	ReasoningTokens         *int64          `json:"reasoning_tokens"`
	RecoveryFrom            *string         `json:"recovery_from"`
	RecoveryReason          *string         `json:"recovery_reason"`
	Refusal                 *string         `json:"refusal"`
	ReportedTokens          *int64          `json:"reported_tokens"`
	RequestedModel          *string         `json:"requested_model"`
	ReservedTokens          int64           `json:"reserved_tokens"`
	RouteID                 string          `json:"route_id"`
	RouteRevisionID         string          `json:"route_revision_id"`
	State                   string          `json:"state"`
	UpstreamStatus          *int32          `json:"upstream_status"`
}

func (a *API) codeAttempts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return UsageList(a.server, r, p, func(item codeAttemptListItem) string { return item.ID }, `SELECT x.account_id::text,x.allowance_charge,x.api_key_id::text,
	x.attribution,x.binding_id::text,x.bound_evidence,
	x.cached_tokens,COALESCE((SELECT v.document->>'codex_cli_identity'='true' FROM olp.code_route_revisions v WHERE v.id=x.route_revision_id),false),to_json(x.created_at)#>>'{}',
	x.end_user_digest,to_json(x.finished_at)#>>'{}',x.id::text,
	x.initial_recovery,x.input_tokens,x.model,
	x.nonexecution,x.operation,x.outcome,
	to_json(x.outcome_observed_at)#>>'{}',x.outcome_origin,x.output_tokens,
	x.paid_binding_id::text,CASE WHEN x.paid_binding_id IS NULL THEN NULL WHEN x.state='prepared' THEN 'pending' WHEN x.state='aborted' THEN 'released'
 WHEN EXISTS(SELECT 1 FROM olp.retained_paid_code_usage r WHERE r.request_id=x.id AND r.charge_complete)
 OR EXISTS(SELECT 1 FROM olp.attempt_usage_facts f WHERE f.request_id=x.id AND f.usage_complete AND f.charge_status<>'billing_uncertain' AND f.estimated_cost IS NOT NULL AND f.charge IS NOT NULL) THEN 'settled' ELSE 'unknown' END,x.paid_provider_id::text,
	x.paid_slot_id::text,x.project_id::text,x.reasoning_tokens,
	prior.id::text,CASE WHEN prior.nonexecution AND prior.outcome_origin='upstream' AND prior.outcome='rejected'
 THEN CASE prior.upstream_status WHEN 401 THEN 'credential_rejected' WHEN 429 THEN 'quota_rejected' END END,x.refusal,
	x.reported_tokens,x.requested_model,x.reserved_tokens,
	x.route_id::text,x.route_revision_id::text,x.state,
	x.upstream_status FROM olp.code_attempts x LEFT JOIN olp.code_attempts prior ON prior.id=x.recovery_from
 AND prior.project_id=x.project_id AND prior.route_id=x.route_id AND prior.api_key_id=x.api_key_id`,
		Match{Field: "binding_id", SQL: `(x.binding_id=$%[1]d::uuid OR x.paid_binding_id=$%[1]d::uuid)`},
		Match{Field: "attempt_id", SQL: `x.id=$%[1]d::uuid`})
}

type codeRefusalListItem struct {
	APIKeyID      string `json:"api_key_id"`
	Code          string `json:"code"`
	EndUserDigest string `json:"end_user_digest"`
	ID            string `json:"id"`
	OccurredAt    string `json:"occurred_at"`
	ProjectID     string `json:"project_id"`
	RouteID       string `json:"route_id"`
}

func (a *API) codeRefusals(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return UsageList(a.server, r, p, func(item codeRefusalListItem) string { return item.ID }, `SELECT x.api_key_id::text,x.code,x.end_user_digest,
	x.id::text,to_json(x.occurred_at)#>>'{}',x.project_id::text,
	x.route_id::text FROM olp.code_refusals x`)
}

type codeTokenWindowListItem struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	Windows   json.RawMessage `json:"windows"`
}

func (a *API) codeTokenWindows(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return List(a.server, r, p, func(item codeTokenWindowListItem) string { return item.ID }, `SELECT x.id::text,x.project_id::text,COALESCE((SELECT jsonb_agg(jsonb_build_object('period',w.period,'starts_at',w.starts_at,'reserved',w.reserved,'measured',w.measured) ORDER BY w.starts_at DESC,w.period) FROM olp.code_token_windows w WHERE w.budget_id=x.id),'[]'::jsonb) FROM olp.code_token_budgets x`)
}
