package accounts

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/plans"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"

	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/grants"
)

type Settings struct {
	Name              string   `json:"name"`
	Enabled           bool     `json:"enabled"`
	Models            []string `json:"models"`
	ExtraUsageEnabled *bool    `json:"extra_usage_enabled"`
	CycleAnchor       *string  `json:"cycle_anchor,omitempty"`
	MaxConcurrency    *int32   `json:"max_concurrency,omitempty"`
}

type Input struct {
	ProjectID    string `json:"project_id"`
	ProviderID   string `json:"provider_id"`
	CredentialID string `json:"credential_id"`
	Settings
}

type Account struct {
	ID       string
	Project  string
	Provider string
	Settings
}

type Granted struct {
	ProviderID string
	Principal  string
}

func (s Settings) Validate() error {
	if err := problem.ValidateText("name", s.Name, 100); err != nil {
		return err
	}
	if err := code.ValidateModels(s.Models); err != nil {
		return problem.Invalid("models", err.Error())
	}
	if s.MaxConcurrency != nil && *s.MaxConcurrency < 1 {
		return problem.Invalid("max_concurrency", "Set a positive generation limit or leave it unset.")
	}
	if s.CycleAnchor == nil {
		return nil
	}
	if _, ok := code.ParseCycleAnchor(*s.CycleAnchor); !ok {
		return problem.Invalid("cycle_anchor", "Use a calendar date as the subscription cycle anchor.")
	}
	return nil
}

func (in Input) Validated() (Input, error) {
	parsed, err := ids.ParseAll([]string{in.ProjectID, in.ProviderID, in.CredentialID})
	if err != nil {
		return Input{}, err
	}
	return Input{ProjectID: parsed[0], ProviderID: parsed[1], CredentialID: parsed[2], Settings: in.Settings}, in.Settings.Validate()
}

func ReadAccounts(ctx context.Context, q database.Queryer) ([]Account, error) {
	rows, err := q.Query(ctx, `SELECT a.id::text,p.name,v.name,a.name,a.enabled,a.models,a.extra_usage_enabled,a.cycle_anchor::text,a.max_concurrency FROM olp.code_accounts a JOIN olp.projects p ON p.id=a.project_id JOIN olp.providers v ON v.id=a.provider_id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Account])
}

func AccountIDs(ctx context.Context, q database.Queryer, projectID, providerID, principal string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT id::text FROM olp.code_accounts WHERE project_id=$1 AND provider_id=$2 AND principal=$3`, projectID, providerID, principal)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func ReadInput(ctx context.Context, q database.Queryer, id string) (Input, error) {
	var in Input
	err := q.QueryRow(ctx, `SELECT project_id::text,provider_id::text,credential_id::text,name,enabled,models,extra_usage_enabled,cycle_anchor::text,max_concurrency FROM olp.code_accounts WHERE id=$1`, id).
		Scan(&in.ProjectID, &in.ProviderID, &in.CredentialID, &in.Name, &in.Enabled, &in.Models, &in.ExtraUsageEnabled, &in.CycleAnchor, &in.MaxConcurrency)
	return in, err
}

func ReadGranted(ctx context.Context, q database.Queryer, providerName, projectID, credentialID string) (Granted, bool, error) {
	var granted Granted
	err := q.QueryRow(ctx, `SELECT p.id::text,c.principal FROM olp.providers p JOIN olp.provider_credentials c ON c.provider_id=p.id JOIN olp.provider_grants g ON g.credential_id=c.id WHERE lower(p.name)=lower($1) AND p.project_id=$2 AND c.id=$3 AND c.principal<>'' AND c.revoked_at IS NULL AND `+grants.LiveCondition+``, providerName, projectID, credentialID).Scan(&granted.ProviderID, &granted.Principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return Granted{}, false, nil
	}
	return granted, err == nil, err
}

const remainingPins = `SELECT count(*) FROM olp.code_pins pin
	JOIN olp.code_bindings b ON b.id=pin.root_id
	JOIN olp.api_keys k ON k.id=b.api_key_id
	JOIN olp.users u ON u.id=k.created_by
	LEFT JOIN olp.workload_issuers wi ON wi.id=k.workload_issuer_id
	JOIN olp.code_routes r ON r.id=b.route_id AND r.project_id=k.project_id
	JOIN olp.projects project ON project.id=r.project_id
	JOIN olp.code_route_revisions v ON v.id=r.latest_revision_id
	JOIN olp.code_pool_accounts pa ON pa.pool_id=(v.document->>'pool_id')::uuid AND pa.account_id=pin.account_id
	JOIN olp.code_pool_keys pk ON pk.pool_id=pa.pool_id AND pk.api_key_id=k.id
	WHERE pin.account_id=x.id AND pin.principal=x.principal AND b.retired_at IS NULL
	AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now())
	AND ` + sessions.LiveKeyIssuerCondition + `
	AND k.policy->'scopes' ? 'inference'
	AND ((coalesce(nullif(k.policy->'allowed_routes','null'::jsonb),'[]'::jsonb)='[]'::jsonb
		AND coalesce(nullif(k.policy->'allowed_route_groups','null'::jsonb),'[]'::jsonb)='[]'::jsonb)
		OR k.policy->'allowed_routes' ? r.slug
		OR EXISTS(SELECT 1 FROM jsonb_array_elements_text(nullif(k.policy->'allowed_route_groups','null'::jsonb)) g(name)
			WHERE project.route_groups->g.name ? r.slug))
	AND v.document->>'enabled'='true' AND (v.connections ? x.provider_id::text
		OR (x.runner_id IS NOT NULL AND EXISTS(SELECT 1 FROM olp.code_published_accounts live
			WHERE live.revision_id=v.id AND live.account_id=x.id AND live.models ? pin.target_model)))
	AND (v.document->'models' ? pin.model OR (v.document->>'model_rewriting'='true'
		AND v.document->'models' ? (v.document->'aliases'->>pin.model)))
	AND v.document->'models' ? pin.target_model
	AND x.models ? pin.target_model`

var accountSelect = `SELECT CASE WHEN r.id IS NOT NULL THEN jsonb_build_object(
 'owned',visible.owned,'billing',r.billing,'placement',r.placement,'provider',r.provider,'build_digest',authority.digest,
 'online',authority.authorized AND coalesce(r.online_until>now(),false) AND r.session_id IS NOT NULL) END AS runner,
 coalesce(r.profile_id,` + adapter.SQLAdapter("p.configuration") + `) AS adapter,
	CASE WHEN visible.owned THEN x.allowance END AS allowance,
	to_json(x.allowance_read_at)#>>'{}' AS allowance_read_at,
	to_json(x.allowance_read_requested_at)#>>'{}' AS allowance_read_requested_at,
	` + adapter.SQLAllowanceSignal("p.configuration") + ` AS allowance_signal,
	` + adapter.SQLAllowanceSignalReason("p.configuration") + ` AS allowance_signal_reason,
	coalesce((SELECT jsonb_agg(jsonb_build_object('class',cd.class,'model',cd.model,'retry_at',cd.retry_at) ORDER BY cd.retry_at,cd.class,cd.model) FROM olp.code_account_cooldowns cd WHERE cd.account_id=x.id AND cd.retry_at>now() AND (cd.model IS NULL OR visible.models ? cd.model)),'[]'::jsonb) AS cooldowns,
	x.credential_id::text AS credential_id,
	to_json(x.cycle_anchor)#>>'{}' AS cycle_anchor,
	x.draining AS draining,
	coalesce(source.live AND NOT x.draining AND olp.code_account_available(x)
		AND EXISTS(SELECT 1 FROM jsonb_array_elements_text(visible.models) m(model)
			WHERE (authority.available_models IS NULL OR authority.available_models ? m.model)
			AND NOT EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=x.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=m.model))),false) AS eligible,
	x.enabled AS enabled,
	x.etag::text AS etag,
	x.extra_usage_enabled AS extra_usage_enabled,
	CASE WHEN c.revoked_at IS NOT NULL OR (x.runner_id IS NOT NULL AND authority.authorized IS NOT TRUE) THEN 'revoked'
		WHEN g.lapsed_at IS NOT NULL OR NOT r.signed_in THEN 'lapsed'
		WHEN g.expires_at<=now() THEN 'expired' ELSE 'current' END AS grant_state,
	x.health AS health,
	to_json(x.health_observed_at)#>>'{}' AS health_observed_at,
	x.id::text AS id,
	to_json((SELECT d.created_at FROM olp.code_decisions d WHERE d.chosen_account_id=x.id ORDER BY d.created_at DESC LIMIT 1))#>>'{}' AS last_activity_at,
	x.max_concurrency AS max_concurrency,
	visible.models AS models,
	x.name AS name,
	x.principal AS principal,
	x.project_id::text AS project_id,
	coalesce(x.provider_id,x.runner_id)::text AS provider_id,
	CASE WHEN visible.owned AND source.live THEN (` + remainingPins + `) ELSE 0 END AS remaining_pins,
	coalesce(x.enabled AND p.state<>'disabled' AND p.project_id=x.project_id
		AND c.provider_id=x.provider_id AND c.principal=x.principal AND c.profile_id='` + plans.ZAIProfile + `'
		AND c.revoked_at IS NULL AND g.lapsed_at IS NULL AND g.expires_at IS NULL AND g.refresh_token_id IS NULL
		AND p.configuration->>'kind'='plugin' AND p.configuration->>'auth_mode'='grant' AND p.configuration->>'profile_id'=c.profile_id,false) AS research_eligible,
	CASE WHEN c.profile_id='` + plans.ZAIProfile + `' AND p.configuration->>'profile_id'=c.profile_id THEN '["search","reader","zread"]'::jsonb ELSE '[]'::jsonb END AS research_services,
	to_json(x.unavailable_until)#>>'{}' AS unavailable_until
	FROM olp.code_accounts x
	LEFT JOIN olp.providers p ON p.id=x.provider_id
	LEFT JOIN olp.provider_credentials c ON c.id=x.credential_id
	LEFT JOIN olp.provider_grants g ON g.credential_id=c.id
	LEFT JOIN olp.code_plugin_runners r ON r.id=x.runner_id
	LEFT JOIN olp.code_plugin_authority authority ON authority.id=x.runner_id AND authority.project_id=x.project_id
	CROSS JOIN LATERAL (
		SELECT x.enabled AND CASE WHEN x.runner_id IS NOT NULL
			THEN authority.authorized AND authority.ready AND authority.identity_id::text=x.principal
			ELSE p.state<>'disabled' AND c.revoked_at IS NULL AND ` + grants.LiveCondition + ` END AS live
		WHERE x.runner_id IS NOT NULL OR g.credential_id IS NOT NULL
	) source`

var AccountListQuery = accountSelect + `
 CROSS JOIN LATERAL (SELECT r.placement IS DISTINCT FROM 'paired' OR r.owner_id::text=$6 AS owned) scope
 JOIN LATERAL (
  SELECT scope.owned, CASE WHEN x.runner_id IS NULL OR (scope.owned AND $7='') THEN x.models ELSE (
   SELECT jsonb_agg(m.model ORDER BY m.ordinal) FROM jsonb_array_elements_text(x.models) WITH ORDINALITY m(model,ordinal)
   WHERE EXISTS(SELECT 1 FROM olp.code_plugin_pool_access grant_scope JOIN olp.code_pools pool ON pool.id=grant_scope.pool_id AND (($7='' AND pool.kind='shared') OR pool.id::text=$7)
    WHERE grant_scope.account_id=x.id AND grant_scope.models ? m.model)
  ) END AS models
 ) visible ON visible.models IS NOT NULL
 AND ($7='' OR EXISTS(SELECT 1 FROM olp.code_pool_accounts pa WHERE pa.account_id=x.id AND pa.pool_id=nullif($7,'')::uuid))`

var accountDocumentQuery = `SELECT to_jsonb(account) FROM (` + accountSelect + ` CROSS JOIN LATERAL (SELECT true AS owned,x.models) visible WHERE x.id=$1) account`

type AccountProfile struct {
	ProjectID string
	Kind      connectors.Kind
	AuthMode  connectors.AuthMode
	ProfileID string
}

func ReadProjectETag(ctx context.Context, tx pgx.Tx, id, viewer string) (string, string, error) {
	var project, etag string
	err := tx.QueryRow(ctx, `SELECT a.project_id::text,a.etag::text FROM olp.code_accounts a
 LEFT JOIN olp.code_plugin_runners r ON r.id=a.runner_id
 WHERE a.id=$1 AND (r.placement IS DISTINCT FROM 'paired' OR r.owner_id::text=$2)`, id, viewer).Scan(&project, &etag)
	return project, etag, err
}

func SetDraining(ctx context.Context, tx pgx.Tx, id string, draining bool, etag string) (json.RawMessage, error) {
	if _, err := tx.Exec(ctx, `UPDATE olp.code_accounts SET draining=$2,etag=$3 WHERE id=$1`, id, draining, etag); err != nil {
		return nil, err
	}
	var body json.RawMessage
	err := tx.QueryRow(ctx, accountDocumentQuery, id).Scan(&body)
	return body, err
}

func ReadProfile(ctx context.Context, tx pgx.Tx, id string) (AccountProfile, error) {
	var project string
	var kind, authMode, profileID *string
	err := tx.QueryRow(ctx, `SELECT a.project_id::text,p.configuration->>'kind',p.configuration->>'auth_mode',p.configuration->>'profile_id' FROM olp.code_accounts a JOIN olp.providers p ON p.id=a.provider_id WHERE a.id=$1`, id).Scan(&project, &kind, &authMode, &profileID)
	if err != nil {
		return AccountProfile{}, err
	}
	return AccountProfile{
		ProjectID: project,
		Kind:      connectors.Kind(config.Value(kind)),
		AuthMode:  connectors.AuthMode(config.Value(authMode)),
		ProfileID: config.Value(profileID),
	}, nil
}

func RequestAllowanceRead(ctx context.Context, tx pgx.Tx, id string) (json.RawMessage, error) {
	if _, err := tx.Exec(ctx, `UPDATE olp.code_accounts SET allowance_read_requested_at=now() WHERE id=$1`, id); err != nil {
		return nil, err
	}
	var body json.RawMessage
	err := tx.QueryRow(ctx, accountDocumentQuery, id).Scan(&body)
	return body, err
}

func Save(ctx context.Context, tx pgx.Tx, p authz.Principal, id, etag string, input Input, existing bool) (json.RawMessage, error) {
	in, err := input.Validated()
	if err != nil {
		return nil, err
	}
	return save(ctx, tx, p, id, etag, in, existing)
}

func save(ctx context.Context, tx pgx.Tx, p authz.Principal, id, etag string, in Input, existing bool) (json.RawMessage, error) {
	if err := p.Project(&in.ProjectID, authz.Change); err != nil {
		return nil, err
	}
	var principal string
	var adapterName *string
	var profileID *string
	err := tx.QueryRow(ctx, `SELECT c.principal,`+adapter.SQLAdapter("p.configuration")+`,p.configuration->>'profile_id' FROM olp.provider_credentials c JOIN olp.providers p ON p.id=c.provider_id JOIN olp.provider_grants g ON g.credential_id=c.id
			WHERE p.id=$1 AND p.project_id=$2 AND c.id=$3 AND (NOT $4 OR (c.revoked_at IS NULL AND `+grants.LiveCondition+`))`, in.ProviderID, in.ProjectID, in.CredentialID, in.Enabled).Scan(&principal, &adapterName, &profileID)
	if err != nil {
		return nil, err
	}
	if principal == "" {
		return nil, problem.Invalid("credential_id", "Enrollment must establish an upstream principal.")
	}
	if in.ExtraUsageEnabled != nil && (adapterName == nil || *adapterName != string(code.AdapterKimiCode)) {
		return nil, problem.Invalid("extra_usage_enabled", "Extra Usage applies only to Kimi Code accounts.")
	}
	if in.CycleAnchor != nil && (profileID == nil || *profileID != plans.QwenTokenPlanProfile && *profileID != plans.QwenTokenPlanCNProfile) {
		return nil, problem.Invalid("cycle_anchor", "A cycle anchor applies only to Qwen Token Plan accounts.")
	}
	if existing {
		var oldPrincipal string
		var oldProvider *string
		if err = tx.QueryRow(ctx, `SELECT principal,provider_id::text FROM olp.code_accounts WHERE id=$1`, id).Scan(&oldPrincipal, &oldProvider); err != nil {
			return nil, err
		}
		if oldProvider == nil || oldPrincipal != principal || *oldProvider != in.ProviderID {
			return nil, problem.Invalid("credential_id", "Account identity cannot change during credential rotation.")
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO olp.code_accounts(id,project_id,provider_id,credential_id,principal,name,enabled,models,extra_usage_enabled,etag,created_by,cycle_anchor,max_concurrency) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT(id) DO UPDATE SET credential_id=excluded.credential_id,name=excluded.name,enabled=excluded.enabled,models=excluded.models,extra_usage_enabled=excluded.extra_usage_enabled,etag=excluded.etag,cycle_anchor=excluded.cycle_anchor,max_concurrency=excluded.max_concurrency,
			health=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN 'unknown' ELSE code_accounts.health END,
			health_observed_at=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN NULL ELSE code_accounts.health_observed_at END,
			unavailable_until=CASE WHEN code_accounts.credential_id<>excluded.credential_id THEN NULL ELSE code_accounts.unavailable_until END`, id, in.ProjectID, in.ProviderID, in.CredentialID, principal, in.Name, in.Enabled, in.Models, in.ExtraUsageEnabled, etag, p.UserID(), in.CycleAnchor, in.MaxConcurrency)
	if err != nil {
		return nil, err
	}
	var body json.RawMessage
	err = tx.QueryRow(ctx, accountDocumentQuery, id).Scan(&body)
	return body, err
}
