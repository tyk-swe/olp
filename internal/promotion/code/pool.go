package code

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/codemode/codeadmin"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/domain/textfield"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
)

type Pool struct {
	ID         string
	Project    string
	Name       string
	OwnerRef   *string
	Accounts   map[string]int64
	APIKeyRefs []string
}

func parsePool(e contract.ConfigurationCodePool, accounts []Account) (Pool, error) {
	if textfield.Validate("code", e.Project, 100) != nil {
		return Pool{}, problem.Invalid("code.pools.project", "Name the project.")
	}
	owner := promotion.Pointer(e.OwnerRef)
	if (e.Kind == contract.ConfigurationCodePoolKindPersonal) != (owner != nil) {
		return Pool{}, problem.Invalid("code.pools.owner_ref", "Personal pools require an explicit owner reference.")
	}
	weights, err := poolAccounts(e, accounts)
	if err != nil {
		return Pool{}, err
	}
	keys := e.ApiKeyRefs.GetOrEmpty()
	pool := Pool{ID: e.Id.String(), Project: e.Project, Name: e.Name, OwnerRef: owner, Accounts: weights, APIKeyRefs: ptr.NonNil(slices.Clone(keys))}
	placeholder := codeadmin.PoolInput{ProjectID: pool.ID, Name: pool.Name, Kind: string(e.Kind), OwnerUserID: placeholderOf(owner, pool.ID), AccountIDs: ptr.NonNil(slices.Sorted(maps.Keys(weights))), AccountWeights: weights, APIKeyIDs: promotion.Map(keys, func(string) string { return pool.ID })}
	if err := placeholder.Validate(); err != nil {
		return Pool{}, err
	}
	if slices.ContainsFunc(keys, func(ref string) bool { return textfield.Validate("code", ref, 200) != nil }) {
		return Pool{}, problem.Invalid("code.pools.api_key_refs", "Use nonempty destination key references.")
	}
	return pool, nil
}

func rekey(weights map[string]int64, key func(string) string) map[string]int64 {
	return promotion.Associate(slices.Collect(maps.Keys(weights)), func(ref string) (string, int64) {
		return key(ref), weights[ref]
	})
}

func poolAccounts(e contract.ConfigurationCodePool, accounts []Account) (map[string]int64, error) {
	weights := rekey(promotion.MapValues(e.Accounts, func(weight int) int64 { return int64(weight) }), parseAccountID)
	undeclared := func(id string) bool {
		return !slices.ContainsFunc(accounts, func(a Account) bool { return a.ID == id && strings.EqualFold(a.Project, e.Project) })
	}
	if len(weights) != len(e.Accounts) || slices.ContainsFunc(slices.Collect(maps.Keys(weights)), undeclared) {
		return nil, problem.Invalid("code.pools.accounts", "Every account must resolve within the pool project.")
	}
	return weights, nil
}

func parseAccountID(ref string) string {
	id, err := ids.Parse(ref)
	if err != nil {
		return ""
	}
	return id
}

func placeholderOf(ref *string, id string) *string {
	if ref == nil {
		return nil
	}
	return &id
}

func (p Pool) kind() string {
	if p.OwnerRef != nil {
		return string(contract.ConfigurationCodePoolKindPersonal)
	}
	return string(contract.ConfigurationCodePoolKindShared)
}

func (p Pool) ownerRefs() []string {
	if p.OwnerRef == nil {
		return []string{}
	}
	return []string{*p.OwnerRef}
}

func readPools(ctx context.Context, q database.Queryer) ([]Pool, error) {
	pools, err := codeadmin.ReadPools(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.Map(pools, func(p codeadmin.Pool) Pool {
		keys := promotion.Map(p.APIKeyIDs, func(id string) string { return codeRef("key", id) })
		return Pool{ID: p.ID, Project: p.Project, Name: p.Name, OwnerRef: optionalRef("user", p.OwnerUserID), Accounts: p.AccountWeights, APIKeyRefs: keys}
	}), nil
}

func renderPool(p Pool) (contract.ConfigurationCodePool, error) {
	id, err := uuid.Parse(p.ID)
	if err != nil {
		return contract.ConfigurationCodePool{}, err
	}
	accounts := promotion.MapValues(p.Accounts, func(weight int64) int { return int(weight) })
	keys := slices.Sorted(slices.Values(p.APIKeyRefs))
	return contract.ConfigurationCodePool{Id: id, Project: p.Project, Name: p.Name, Kind: contract.ConfigurationCodePoolKind(p.kind()), OwnerRef: promotion.Nullable(p.OwnerRef), Accounts: accounts, ApiKeyRefs: nullable.NewNullableWithValue(ptr.NonNil(slices.Clone(keys)))}, nil
}

func resolvePool(ctx context.Context, q database.Queryer, p Pool, desired Desired, directory promotion.Directory, accountIDs map[string]string) (resolved[codeadmin.PoolInput], error) {
	projectID, err := projectOf(directory, p.Project)
	if err != nil {
		return resolved[codeadmin.PoolInput]{}, err
	}
	ownerID, err := owner(ctx, q, p.OwnerRef, projectID, desired.bindings.users)
	if err != nil {
		return resolved[codeadmin.PoolInput]{}, err
	}
	keys, err := keysOf(ctx, q, p.APIKeyRefs, projectID, ownerID, desired.bindings.keys)
	if err != nil {
		return resolved[codeadmin.PoolInput]{}, err
	}
	derived, err := derivedID("pool", projectID, p.ID)
	if err != nil {
		return resolved[codeadmin.PoolInput]{}, err
	}
	unique := !slices.ContainsFunc(desired.Code.Pools, func(other Pool) bool {
		return other.ID != p.ID && strings.EqualFold(other.Project, p.Project) && other.Name == p.Name && other.kind() == p.kind() && boundOr(other.OwnerRef, desired.bindings.users) == boundOr(p.OwnerRef, desired.bindings.users)
	})
	candidates, err := codeadmin.PoolCandidates(ctx, q, p.ID, derived, codeadmin.PoolMatch{ProjectID: projectID, Name: p.Name, Kind: p.kind(), OwnerUserID: ownerID})
	if err != nil {
		return resolved[codeadmin.PoolInput]{}, err
	}
	to, err := mapped(p.ID, projectID, derived, unique, candidates)
	weights := rekey(p.Accounts, func(ref string) string { return accountIDs[ref] })
	input := codeadmin.PoolInput{ProjectID: projectID, Name: p.Name, Kind: p.kind(), OwnerUserID: ownerID, AccountIDs: ptr.NonNil(slices.Sorted(maps.Keys(weights))), AccountWeights: weights, APIKeyIDs: ptr.NonNil(slices.Sorted(slices.Values(keys)))}
	return resolved[codeadmin.PoolInput]{ref: p.ID, to: to, input: input}, err
}

func poolChange(ctx context.Context, q database.Queryer, p resolved[codeadmin.PoolInput]) (change, error) {
	action, err := compared(ctx, q, p, codeadmin.ReadPoolInput)
	return change{
		item: promotion.Item{Kind: contract.ConfigurationPlanItemKindCodePool, Key: p.ref, Action: action},
		write: func(ctx context.Context, tx pgx.Tx, principal authz.Principal) error {
			_, err := codeadmin.SavePool(ctx, tx, principal, p.to.id, ids.New(), p.input, p.to.existing)
			return err
		},
	}, err
}
