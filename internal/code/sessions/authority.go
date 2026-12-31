package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
)

// LiveGrantCondition checks the provider grant joined as g in code account queries.
const LiveGrantCondition = "g.lapsed_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>now())"

const LiveKeyIssuerCondition = `(k.workload_issuer_id IS NULL OR wi.document->>'enabled'='true') AND u.active AND u.oidc_authorized
	AND (u.access_scope='global' OR EXISTS(SELECT 1 FROM olp.effective_project_members m WHERE m.user_id=u.id AND m.project_id=r.project_id))`

func codeAuthority(ctx context.Context, tx pgx.Tx, in Admission, a *authority.Authority) error {
	return codeAuthorityFor(ctx, tx, in, a, codeInference)
}

func codeAuthorityCheck(ctx context.Context, tx pgx.Tx, in Admission, a *authority.Authority, operation codeAuthorityOperation) error {
	_, err := codeAuthorityDocument(ctx, tx, in, a, operation, false)
	return err
}

type codeAuthorityOperation uint8

const (
	codeInference codeAuthorityOperation = iota
	codeResearch
	codeModels
	codePaidInference
	codeThreadStatus
)

func (o codeAuthorityOperation) loadsEndUsers() bool {
	return o == codeInference || o == codePaidInference || o == codeResearch
}

func codeAuthorityFor(ctx context.Context, tx pgx.Tx, in Admission, a *authority.Authority, operation codeAuthorityOperation) error {
	_, err := codeAuthorityDocument(ctx, tx, in, a, operation, operation.loadsEndUsers())
	return err
}

func loadCodeProjectEndUser(ctx context.Context, q database.Queryer, projectID, digest string, templates authority.LimitTemplates) (*authority.ProjectEndUsers, error) {
	var active, found, blocked bool
	var template *string
	var rawLimits []byte
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.project_end_users WHERE project_id=$1),
		u.end_user_digest IS NOT NULL, u.limit_template, u.limits, COALESCE(u.blocked, false)
		FROM (SELECT 1) AS probe
		LEFT JOIN olp.project_end_users u ON u.project_id=$1 AND $2<>'' AND u.end_user_digest=$2`,
		projectID, digest).Scan(&active, &found, &template, &rawLimits, &blocked)
	if err != nil {
		return nil, err
	}
	if !found {
		return authority.NewScopedProjectEndUsers(active, "", nil), nil
	}
	var custom authority.AdmissionLimits
	if len(rawLimits) > 0 {
		if err = json.Unmarshal(rawLimits, &custom); err != nil {
			return nil, err
		}
	}
	compiled, err := authority.CompileProjectEndUserEntry(templates, template, custom, blocked)
	if err != nil {
		return nil, err
	}
	return authority.NewScopedProjectEndUsers(active, digest, &compiled), nil
}

func codeAuthorityDocument(ctx context.Context, tx pgx.Tx, in Admission, a *authority.Authority, operation codeAuthorityOperation, loadEndUsers bool) (code.Route, error) {
	var policy, document []byte
	var groups authority.RouteGroups
	var templates authority.LimitTemplates
	err := tx.QueryRow(ctx, `SELECT k.id::text,k.lookup_id,k.created_by::text,k.project_id::text,k.policy,k.expires_at,k.revoked_at,v.document,COALESCE(p.attribution_policy,'{}'::jsonb),COALESCE(p.route_groups,'{}'::jsonb),COALESCE(k.limit_lookup_id,k.lookup_id),COALESCE(p.limit_templates,'{}'::jsonb),p.end_user_policy,k.budget_group_id::text,g.limit_template,g.requests_per_minute,g.tokens_per_minute,g.max_concurrency,g.daily_cost_limit::text,g.monthly_cost_limit::text,g.weekly_cost_limit::text,COALESCE(g.cost_basis,'cost'),k.workload_issuer_id::text,COALESCE(k.workload_digest,''),COALESCE(k.workload_mapping,''),COALESCE(wi.etag::text,'')
		FROM olp.api_keys k LEFT JOIN olp.workload_issuers wi ON wi.id=k.workload_issuer_id LEFT JOIN olp.budget_groups g ON g.id=k.budget_group_id LEFT JOIN olp.projects p ON p.id=k.project_id JOIN olp.users u ON u.id=k.created_by JOIN olp.code_routes r ON r.id=$2 JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id
		WHERE k.id=$1 AND `+LiveKeyIssuerCondition, in.APIKeyID, in.Route.ID).Scan(&a.ID, &a.LookupID, &a.Issuer, &a.ProjectID, &policy, &a.ExpiresAt, &a.RevokedAt, &document, &a.ProjectAttributionPolicy, &groups, &a.LimitLookupID, &templates, &a.ProjectEndUserPolicy, &a.BudgetGroup.ID, &a.BudgetGroup.LimitTemplate, &a.BudgetGroup.Limits.RequestsPerMinute, &a.BudgetGroup.Limits.TokensPerMinute, &a.BudgetGroup.Limits.MaxConcurrency, &a.BudgetGroup.Limits.DailyCostLimit, &a.BudgetGroup.Limits.MonthlyCostLimit, &a.BudgetGroup.Limits.WeeklyCostLimit, &a.BudgetGroup.Limits.CostBasis, &a.WorkloadIssuerID, &a.WorkloadDigest, &a.WorkloadMapping, &a.WorkloadRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return code.Route{}, code.Refuse(403, "code_permission_denied")
	}
	if err != nil {
		return code.Route{}, err
	}
	if err = json.Unmarshal(policy, &a.Policy); err != nil {
		return code.Route{}, err
	}
	if err = a.BindLimitTemplates(templates); err != nil {
		return code.Route{}, err
	}
	if loadEndUsers {
		if a.ProjectID == nil {
			a.ProjectEndUsers = nil
		} else {
			endUsers, err := loadCodeProjectEndUser(ctx, tx, *a.ProjectID, in.EndUserDigest, templates)
			if err != nil {
				return code.Route{}, err
			}
			a.ProjectEndUsers = endUsers
		}
	}
	if err = a.BindRouteGroups(groups); err != nil {
		return code.Route{}, err
	}
	var current code.Route
	if err = json.Unmarshal(document, &current); err != nil {
		return code.Route{}, err
	}
	if !in.Route.Enabled || !current.Enabled || current.ID != in.Route.ID || current.Slug != in.Route.Slug || current.ProjectID != in.Route.ProjectID || current.PoolID != in.Route.PoolID ||
		!a.Allows("inference", in.Route.Slug, &in.Route.ProjectID, time.Now()) {
		return code.Route{}, code.Refuse(403, "code_permission_denied")
	}
	if operation == codeInference || operation == codePaidInference {
		if _, err := current.ResolveModel(code.Operation{Model: in.Operation.PublicModel()}); err != nil {
			return code.Route{}, err
		}
	}
	if (operation == codeInference || operation == codePaidInference) && (!slices.Contains(in.Route.Models, in.Operation.Model) || !slices.Contains(current.Models, in.Operation.Model)) {
		return code.Route{}, code.Refuse(403, "code_model_denied")
	}
	if in.Recovery != nil && (current.RevisionID != in.Route.RevisionID || current.InitialRecoveryAttempts < in.Recovery.Number) {
		return code.Route{}, code.Refuse(409, "code_recovery_policy_changed")
	}
	if operation == codeModels && current.RevisionID != in.Route.RevisionID {
		return code.Route{}, code.Refuse(409, "code_route_revision_changed")
	}
	if operation == codeResearch && (current.RevisionID != in.Route.RevisionID || current.Tools == nil || in.Route.Tools == nil ||
		current.Tools.AccountID != in.Route.Tools.AccountID || !slices.Equal(current.Tools.Services, in.Route.Tools.Services)) {
		return code.Route{}, code.Refuse(409, "code_research_revision_changed")
	}
	var assigned, paid bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_pool_keys pk JOIN olp.code_pools p ON p.id=pk.pool_id JOIN olp.api_keys k ON k.id=pk.api_key_id
		WHERE p.id=$1 AND pk.api_key_id=$2 AND p.project_id=$3 AND (p.kind='shared' OR p.owner_user_id=k.created_by)), $6::bool AND EXISTS(SELECT 1 FROM olp.code_paid_bindings b WHERE b.route_id=$7 AND b.api_key_id=$2 AND b.conversation=$4 AND b.model=$5)`, in.Route.PoolID, in.APIKeyID, in.Route.ProjectID, in.Operation.Identity.Conversation, in.Operation.PublicModel(), operation == codeInference, in.Route.ID).Scan(&assigned, &paid)
	if err != nil {
		return code.Route{}, err
	}
	if !assigned {
		return code.Route{}, code.Refuse(403, "code_pool_denied")
	}
	if paid {
		return code.Route{}, code.Refuse(409, "code_paid_target_conflict")
	}
	return current, nil
}
