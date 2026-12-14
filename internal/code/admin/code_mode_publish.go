package admin

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/routing"
)

func validateCodePublicationRoute(ctx context.Context, tx pgx.Tx, route code.Route) error {
	if err := route.ValidateAliases(); err != nil {
		return problem.Invalid("aliases", err.Error())
	}
	if err := route.ValidateModelPools(); err != nil {
		return problem.Invalid("model_pools", err.Error())
	}
	if err := route.Tools.Validate(); err != nil {
		return problem.Invalid("tools", err.Error())
	}
	if route.Tools != nil {
		if _, err := sessions.ResearchAccount(ctx, tx, route); err != nil {
			return err
		}
	}
	if !route.Enabled {
		return nil
	}
	for _, model := range route.Models {
		if _, paid := route.AllPaidTargets()[model]; paid {
			continue
		}
		var available bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_pool_accounts pa JOIN olp.code_accounts a ON a.id=pa.account_id JOIN olp.provider_credentials c ON c.id=a.credential_id JOIN olp.provider_grants g ON g.credential_id=c.id
			WHERE pa.pool_id=$1 AND a.enabled AND a.project_id=$2 AND a.models ? $3 AND c.revoked_at IS NULL AND `+grants.LiveCondition+` AND c.principal=a.principal
			UNION ALL
			SELECT 1 FROM olp.code_plugin_pool_access x JOIN olp.code_accounts a ON a.id=x.account_id
            JOIN olp.code_plugin_runners r ON r.id=x.account_id AND r.billing='included' AND ($4 OR r.profile_id NOT LIKE 'magpie-gemini-%')
			WHERE x.pool_id=$1 AND a.enabled AND a.project_id=$2 AND x.ready AND x.models ? $3)`, route.PoolID, route.ProjectID, model, route.Translates()).Scan(&available)
		if err != nil {
			return err
		}
		if !available {
			return problem.Invalid("models", "Every model needs an enrolled pool account.")
		}
	}
	return nil
}

func resolvePublishedPaidConnections(ctx context.Context, tx pgx.Tx, route code.Route, frozenPaid map[string]routing.Provider) ([]byte, error) {
	paidProviders, err := CodePaidProviders(ctx, tx, route)
	if err != nil {
		return nil, err
	}
	for model, target := range route.AllPaidTargets() {
		if target.RunnerID == "" {
			continue
		}
		if frozenPaid != nil {
			return nil, problem.Invalid("paid_targets", "Pair and approve metered runners on this installation.")
		}
		if err := validatePaidRunner(ctx, tx, route, model, target, paidProviders[target.ProviderID]); err != nil {
			return nil, err
		}
	}
	if frozenPaid != nil {
		if len(frozenPaid) != len(paidProviders) {
			return nil, problem.Invalid("paid_connections", "Frozen metered providers must match the published paid targets.")
		}
		for id := range frozenPaid {
			if _, ok := paidProviders[id]; !ok {
				return nil, problem.Invalid("paid_connections", "Frozen metered providers must match the published paid targets.")
			}
		}
		if err := ValidateCodePaidProviders(route, frozenPaid); err != nil {
			return nil, err
		}
		return json.Marshal(frozenPaid)
	}
	return json.Marshal(paidProviders)
}

func resolvePublishedPoolConnections(ctx context.Context, tx pgx.Tx, poolID string, frozen map[string]connection.Configuration) ([]byte, []code.Adapter, error) {
	connections, adapters, err := codePublication(ctx, tx, poolID)
	if err != nil {
		return nil, nil, err
	}
	if frozen == nil {
		return connections, adapters, nil
	}
	var current map[string]struct {
		Kind connectors.Kind `json:"kind"`
	}
	if err := json.Unmarshal(connections, &current); err != nil {
		return nil, nil, err
	}
	if len(current) != len(frozen) {
		return nil, nil, problem.Invalid("connections", "Frozen providers must match the publication pool.")
	}
	for provider, cfg := range frozen {
		actual, ok := current[provider]
		if !ok {
			return nil, nil, problem.Invalid("connections", "Frozen providers must match the publication pool.")
		}
		if actual.Kind == adapter.RunnerKind || cfg.Kind == adapter.RunnerKind {
			return nil, nil, problem.Invalid("connections", "Runner connections are local to this installation and cannot be promoted.")
		}
		if _, ok := adapter.ForConnection(cfg.Kind, cfg.AuthMode, cfg.ProfileID); !ok {
			return nil, nil, problem.Invalid("connections", "Frozen connections must support a coding adapter.")
		}
	}
	encoded, err := json.Marshal(frozen)
	if err != nil {
		return nil, nil, err
	}
	return encoded, adapters, nil
}

func validatePaidRunner(ctx context.Context, tx pgx.Tx, route code.Route, model string, target code.PaidTarget, provider routing.Provider) error {
	var id string
	err := tx.QueryRow(ctx, `SELECT coalesce((SELECT x.profile_id
		FROM olp.code_plugin_pool_access x JOIN olp.code_accounts a ON a.id=x.account_id
		JOIN olp.code_plugin_runners r ON r.id=x.account_id AND r.billing='metered'
		WHERE x.pool_id=$1 AND a.project_id=$2 AND a.id=$3 AND a.enabled AND x.ready AND x.models ? $4),'')`,
		route.PoolID, route.ProjectID, target.RunnerID, model).Scan(&id)
	if err != nil {
		return err
	}
	vendor, ok := adapter.Lookup(code.Adapter(id))
	protocol, served := routing.CodePaidProtocol(provider, model)
	if !ok || !served || adapter.RunnerProtocol(vendor.Adapter) != protocol || !vendor.ServesModel(protocol, model) {
		return problem.Invalid("paid_targets", "Choose an online metered runner in this pool that supports the billing profile's model and protocol.")
	}
	return nil
}
