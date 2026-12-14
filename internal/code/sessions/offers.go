package sessions

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/client"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Store) Models(ctx context.Context, route code.Route, key string) (client.Offers, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var authority keyauthority.Authority
	if err := codeAuthorityFor(ctx, tx, Admission{Route: route, APIKeyID: key}, &authority, codeModels); err != nil {
		return nil, err
	}
	return Offers(ctx, tx, route.RevisionID, key)
}

func Offers(ctx context.Context, db database.Queryer, revision string, keys ...string) (client.Offers, error) {
	rows, err := db.Query(ctx, `SELECT DISTINCT (SELECT coalesce(jsonb_agg(m.model ORDER BY m.ordinal),'[]'::jsonb) FROM jsonb_array_elements_text(a.models) WITH ORDINALITY AS m(model,ordinal)
 WHERE NOT EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=m.model))),`+adapter.SQLAdapter("(v.connections->(a.provider_id::text))")+`,CASE WHEN v.document->>'paid_participation'='true' THEN jsonb_build_object('route',v.document,'connections',v.paid_connections) ELSE NULL END
 FROM olp.code_route_revisions v LEFT JOIN LATERAL(
 SELECT live.models,live.provider_id,a.id FROM olp.code_plan_accounts live
 JOIN olp.code_accounts a ON a.id=live.account_id
 WHERE live.revision_id=v.id AND olp.code_account_available(a) AND NOT a.draining
 )a ON true WHERE v.id=$1`, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var publication []byte
	offers := client.Offers{}
	for rows.Next() {
		var models []string
		var adapter *string
		if err := rows.Scan(&models, &adapter, &publication); err != nil {
			return nil, err
		}
		if adapter != nil {
			offers = append(offers, client.Offer{Adapter: code.Adapter(*adapter), Models: models})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(publication) == 0 {
		return offers, nil
	}
	var published struct {
		Route       code.Route                  `json:"route"`
		Connections map[string]routing.Provider `json:"connections"`
	}
	if err := json.Unmarshal(publication, &published); err != nil {
		return nil, err
	}
	route, paid := published.Route, published.Connections
	key := ""
	if len(keys) > 0 {
		key = keys[0]
	}
	for model, target := range route.AllPaidTargets() {
		provider, ok := paid[target.ProviderID]
		slot := slices.IndexFunc(provider.Slots, func(slot routing.Slot) bool { return slot.ID == target.SlotID })
		if !ok || slot < 0 || provider.Slots[slot].CredentialID == nil || provider.Slots[slot].CredentialVersion == nil {
			continue
		}
		selected := provider.Slots[slot]
		if key != "" && !selected.Allows(model, route.Slug, key) {
			continue
		}
		_, fallback := route.PaidFallbackTargets[model]
		err := paidCodeTarget(ctx, db, PaidAdmission{
			Admission: Admission{Route: route, APIKeyID: key, Operation: code.Operation{Model: model}},
			Provider:  provider, Slot: selected, Fallback: fallback,
		}, false)
		if err != nil {
			continue
		}
		protocol, ok := routing.CodePaidProtocol(provider, model)
		if ok {
			_, streaming := routing.CodePaidProtocol(provider, model, "streaming")
			offers = append(offers, client.Offer{PaidProtocol: protocol, PaidStreaming: streaming, Models: []string{model}})
		}
	}
	return offers, nil
}
