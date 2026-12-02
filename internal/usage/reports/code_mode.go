package reports

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/codemode/codeadmin"
)

func (s *API) registerCodeMode(mux *http.ServeMux) {
	s.Access.Route(mux, "GET /api/v1/code/attempts", s.codeAttempts)
	s.Access.Route(mux, "GET /api/v1/code/decisions", s.codeDecisions)
	s.Access.Route(mux, "GET /api/v1/code/refusals", s.codeRefusals)
	s.Access.Route(mux, "GET /api/v1/code/token-windows", s.codeTokenWindows)
}

func (s *API) codeDecisions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return codeadmin.List(s.Access, r, p, `SELECT to_jsonb(x) FROM olp.code_decisions x`,
		codeadmin.Match{Field: "account_id", SQL: `x.chosen_account_id=$%[1]d::uuid`},
		codeadmin.Match{Field: "attempt_id", SQL: `x.attempt_id=$%[1]d::uuid`},
		codeadmin.Match{Field: "attempt_ids", SQL: `x.attempt_id=ANY($%[1]d::uuid[])`, Many: true})
}

func (s *API) codeAttempts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return codeadmin.UsageList(s.Access, r, p, `SELECT jsonb_build_object(
'upstream_status',x.upstream_status,'outcome_origin',x.outcome_origin,'outcome',x.outcome,'outcome_observed_at',x.outcome_observed_at,
'account_id',x.account_id,'api_key_id',x.api_key_id,'binding_id',x.binding_id,'bound_evidence',x.bound_evidence,
'cached_tokens',x.cached_tokens,'created_at',x.created_at,'finished_at',x.finished_at,'id',x.id,
'input_tokens',x.input_tokens,'model',x.model,'operation',x.operation,'output_tokens',x.output_tokens,
'project_id',x.project_id,'reasoning_tokens',x.reasoning_tokens,'refusal',x.refusal,'allowance_charge',x.allowance_charge,'reported_tokens',x.reported_tokens,
'reserved_tokens',x.reserved_tokens,'route_id',x.route_id,'state',x.state,'route_revision_id',x.route_revision_id,
'end_user_digest',x.end_user_digest,'attribution',x.attribution,'paid_binding_id',x.paid_binding_id,'paid_provider_id',x.paid_provider_id,
'paid_slot_id',x.paid_slot_id,'requested_model',x.requested_model,
'initial_recovery',x.initial_recovery,'nonexecution',x.nonexecution,'recovery_from',prior.id,
'recovery_reason',CASE WHEN prior.nonexecution AND prior.outcome_origin='upstream' AND prior.outcome='rejected'
 THEN CASE prior.upstream_status WHEN 401 THEN 'credential_rejected' WHEN 429 THEN 'quota_rejected' END END,
'codex_cli_identity_enabled',COALESCE((SELECT v.document->>'codex_cli_identity'='true' FROM olp.code_route_revisions v WHERE v.id=x.route_revision_id),false),
'paid_monetary_state',CASE WHEN x.paid_binding_id IS NULL THEN NULL WHEN x.state='prepared' THEN 'pending' WHEN x.state='aborted' THEN 'released'
 WHEN EXISTS(SELECT 1 FROM olp.retained_paid_code_usage r WHERE r.request_id=x.id AND r.charge_complete)
 OR EXISTS(SELECT 1 FROM olp.attempt_usage_facts f WHERE f.request_id=x.id AND f.usage_complete AND f.charge_status<>'billing_uncertain' AND f.estimated_cost IS NOT NULL AND f.charge IS NOT NULL) THEN 'settled' ELSE 'unknown' END
) FROM olp.code_attempts x LEFT JOIN olp.code_attempts prior ON prior.id=x.recovery_from
 AND prior.project_id=x.project_id AND prior.route_id=x.route_id AND prior.api_key_id=x.api_key_id`,
		codeadmin.Match{Field: "binding_id", SQL: `(x.binding_id=$%[1]d::uuid OR x.paid_binding_id=$%[1]d::uuid)`},
		codeadmin.Match{Field: "attempt_id", SQL: `x.id=$%[1]d::uuid`})
}

func (s *API) codeRefusals(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return codeadmin.UsageList(s.Access, r, p, `SELECT to_jsonb(x) FROM olp.code_refusals x`)
}

func (s *API) codeTokenWindows(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return codeadmin.List(s.Access, r, p, `SELECT jsonb_build_object('id',x.id,'project_id',x.project_id,'windows',COALESCE((SELECT jsonb_agg(jsonb_build_object('period',w.period,'starts_at',w.starts_at,'reserved',w.reserved,'measured',w.measured) ORDER BY w.starts_at DESC,w.period) FROM olp.code_token_windows w WHERE w.budget_id=x.id),'[]'::jsonb)) FROM olp.code_token_budgets x`)
}
