package code

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/code/admin"
	codeaccounts "github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/project"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/internal/release"
)

type Code struct {
	Accounts []Account
	Pools    []Pool
	Routes   []Route
	Budgets  []Budget
}

type Desired struct {
	Code     Code
	bindings bindings
}

type bindings struct {
	credentials map[string]string
	users       map[string]string
	keys        map[string]string
}

type change struct {
	item  promotion.Item
	write func(context.Context, pgx.Tx, authz.Principal) error
}

type resolution struct {
	accounts []resolved[codeaccounts.Input]
	pools    []resolved[admin.PoolInput]
	routes   []resolved[routeInput]
	budgets  []resolved[admin.BudgetInput]
}

func Parse(document *contract.ConfigurationCode, declared *contract.ConfigurationCodeBindings, names promotion.Names, deps provider.Deps) (Desired, error) {
	codeBindings := ptr.Value(declared)
	values := bindings{credentials: uuids(codeBindings.Credentials), users: uuids(codeBindings.Users), keys: uuids(codeBindings.ApiKeys)}
	if document == nil {
		return Desired{}, onlyDeclared(values, Code{})
	}
	code, err := parseCode(*document, names, deps)
	if err != nil {
		return Desired{}, err
	}
	if err := onlyDeclared(values, code); err != nil {
		return Desired{}, err
	}
	return Desired{Code: code, bindings: values}, nil
}

func parseCode(document contract.ConfigurationCode, names promotion.Names, deps provider.Deps) (Code, error) {
	accountEntries, poolEntries, routeEntries, budgetEntries := document.Accounts.GetOrEmpty(), document.Pools.GetOrEmpty(), document.Routes.GetOrEmpty(), document.Budgets.GetOrEmpty()
	ids := slices.Concat(
		promotion.Map(accountEntries, func(e contract.ConfigurationCodeAccount) string { return e.Id.String() }),
		promotion.Map(poolEntries, func(e contract.ConfigurationCodePool) string { return e.Id.String() }),
		promotion.Map(routeEntries, func(e contract.ConfigurationCodeRoute) string { return e.Id.String() }),
		promotion.Map(budgetEntries, func(e contract.ConfigurationCodeBudget) string { return e.Id.String() }),
	)
	if len(slices.Compact(slices.Sorted(slices.Values(ids)))) != len(ids) {
		return Code{}, problem.Invalid("code", "Use distinct artifact resource references.")
	}
	accounts, err := promotion.TryMap(accountEntries, parseAccount)
	if err != nil {
		return Code{}, err
	}
	pools, err := promotion.TryMap(poolEntries, func(e contract.ConfigurationCodePool) (Pool, error) { return parsePool(e, accounts) })
	if err != nil {
		return Code{}, err
	}
	routes, err := promotion.TryMapIndex(routeEntries, func(i int, e contract.ConfigurationCodeRoute) (Route, error) {
		return parseRoute(e, routeEntries[:i], accounts, pools, names, deps)
	})
	if err != nil {
		return Code{}, err
	}
	budgets, err := promotion.TryMap(budgetEntries, func(e contract.ConfigurationCodeBudget) (Budget, error) { return parseBudget(e, routes) })
	if err != nil {
		return Code{}, err
	}
	return Code{Accounts: accounts, Pools: pools, Routes: routes, Budgets: budgets}, nil
}

func onlyDeclared(values bindings, code Code) error {
	groups := []struct {
		values map[string]string
		refs   []string
	}{
		{values.credentials, slices.Concat(promotion.Map(code.Accounts, func(a Account) string { return a.CredentialRef }), slices.Concat(promotion.Map(code.Routes, Route.credentialRefs)...))},
		{values.users, slices.Concat(promotion.Map(code.Pools, Pool.ownerRefs)...)},
		{values.keys, slices.Concat(slices.Concat(promotion.Map(code.Routes, Route.keyRefs)...), slices.Concat(promotion.Map(code.Pools, func(p Pool) []string { return p.APIKeyRefs })...), slices.Concat(promotion.Map(code.Budgets, Budget.keyRefs)...))},
	}
	for _, group := range groups {
		for ref := range group.values {
			if !slices.Contains(group.refs, ref) {
				return problem.Invalid("code_bindings", "Bind only references declared in code configuration.")
			}
		}
	}
	return nil
}

func Read(ctx context.Context, q database.Queryer) (Code, error) {
	accounts, err := readAccounts(ctx, q)
	if err != nil {
		return Code{}, err
	}
	pools, err := readPools(ctx, q)
	if err != nil {
		return Code{}, err
	}
	routes, err := readRoutes(ctx, q)
	if err != nil {
		return Code{}, err
	}
	budgets, err := readBudgets(ctx, q)
	if err != nil {
		return Code{}, err
	}
	return Code{Accounts: accounts, Pools: pools, Routes: routes, Budgets: budgets}, nil
}

func Render(code Code) (*contract.ConfigurationCode, error) {
	if len(code.Accounts)+len(code.Pools)+len(code.Routes)+len(code.Budgets) == 0 {
		return nil, nil
	}
	accounts, err := promotion.TryMap(slices.SortedFunc(slices.Values(code.Accounts), func(x, y Account) int { return cmp.Compare(x.ID, y.ID) }), renderAccount)
	if err != nil {
		return nil, err
	}
	pools, err := promotion.TryMap(slices.SortedFunc(slices.Values(code.Pools), func(x, y Pool) int { return cmp.Compare(x.ID, y.ID) }), renderPool)
	if err != nil {
		return nil, err
	}
	routes, err := promotion.TryMap(slices.SortedFunc(slices.Values(code.Routes), func(x, y Route) int { return cmp.Compare(x.ID, y.ID) }), renderRoute)
	if err != nil {
		return nil, err
	}
	budgets, err := promotion.TryMap(slices.SortedFunc(slices.Values(code.Budgets), func(x, y Budget) int { return cmp.Compare(x.ID, y.ID) }), renderBudget)
	if err != nil {
		return nil, err
	}
	return &contract.ConfigurationCode{Accounts: nullable.NewNullableWithValue(accounts), Pools: nullable.NewNullableWithValue(pools), Routes: nullable.NewNullableWithValue(routes), Budgets: nullable.NewNullableWithValue(budgets)}, nil
}

type standalonePlanner struct{ promotion.Planner }

func Planner(desired Desired, deps provider.Deps) standalonePlanner {
	return standalonePlanner{SectionPlanner(desired, deps)}
}

func (p standalonePlanner) Plan(ctx context.Context, q database.Queryer) ([]promotion.Item, error) {
	directory, err := project.ReadDirectory(ctx, q)
	if err != nil {
		return nil, err
	}
	return p.Planner.Plan(ctx, q, directory)
}

func SectionPlanner(desired Desired, deps provider.Deps) promotion.Planner {
	return promotion.Planner{
		Authorize: func(_ context.Context, _ database.Queryer, p authz.Principal, directory promotion.Directory) error {
			return authorize(p, desired.Code, directory)
		},
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			changes, err := plan(ctx, q, desired, deps, directory)
			if err != nil {
				return nil, err
			}
			return promotion.Map(changes, func(c change) promotion.Item { return c.item }), nil
		},
	}
}

func Applier(desired Desired, deps provider.Deps) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		directory, err := project.ReadDirectory(ctx, tx)
		if err != nil {
			return release.Changes{}, err
		}
		return ApplierWithDirectory(desired, deps, directory)(ctx, tx, p)
	}
}

func ApplierWithDirectory(desired Desired, deps provider.Deps, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		changes, err := plan(ctx, tx, desired, deps, directory)
		if err != nil {
			return release.Changes{}, err
		}
		pending := promotion.Filter(changes, func(c change) bool { return c.item.Action != contract.ConfigurationPlanItemActionNoop })
		for _, c := range pending {
			if err := c.write(ctx, tx, p); err != nil {
				return release.Changes{}, err
			}
		}
		return release.Changes{Snapshot: len(pending) > 0}, nil
	}
}

func authorize(p authz.Principal, code Code, directory promotion.Directory) error {
	names := slices.Concat(
		promotion.Map(code.Accounts, func(a Account) string { return a.Project }),
		promotion.Map(code.Pools, func(p Pool) string { return p.Project }),
		promotion.Map(code.Routes, func(r Route) string { return r.Project }),
		promotion.Map(code.Budgets, func(b Budget) string { return b.Project }),
	)
	for _, name := range names {
		id, err := projectOf(directory, name)
		if err != nil {
			return err
		}
		if err := p.Project(&id, authz.Change); err != nil {
			return err
		}
	}
	return nil
}

func plan(ctx context.Context, q database.Queryer, desired Desired, deps provider.Deps, directory promotion.Directory) ([]change, error) {
	r, err := resolve(ctx, q, desired, directory, deps)
	if err != nil {
		return nil, err
	}
	accounts, err := promotion.TryMap(r.accounts, func(a resolved[codeaccounts.Input]) (change, error) { return accountChange(ctx, q, a) })
	if err != nil {
		return nil, err
	}
	pools, err := promotion.TryMap(r.pools, func(p resolved[admin.PoolInput]) (change, error) { return poolChange(ctx, q, p) })
	if err != nil {
		return nil, err
	}
	routes, err := promotion.TryMap(r.routes, func(route resolved[routeInput]) (change, error) { return routeChange(ctx, q, route) })
	if err != nil {
		return nil, err
	}
	budgets, err := promotion.TryMap(r.budgets, func(b resolved[admin.BudgetInput]) (change, error) { return budgetChange(ctx, q, b) })
	if err != nil {
		return nil, err
	}
	return slices.Concat(accounts, pools, routes, budgets), nil
}

func resolve(ctx context.Context, q database.Queryer, desired Desired, directory promotion.Directory, deps provider.Deps) (resolution, error) {
	accounts, err := promotion.TryMap(desired.Code.Accounts, func(a Account) (resolved[codeaccounts.Input], error) {
		return resolveAccount(ctx, q, a, directory, desired.bindings.credentials)
	})
	if err != nil {
		return resolution{}, err
	}
	pools, err := promotion.TryMap(desired.Code.Pools, func(p Pool) (resolved[admin.PoolInput], error) {
		return resolvePool(ctx, q, p, desired, directory, destinations(accounts))
	})
	if err != nil {
		return resolution{}, err
	}
	in := scope{directory: directory, bindings: desired.bindings, deps: deps, accounts: accounts, pools: pools}
	routes, err := promotion.TryMap(desired.Code.Routes, func(r Route) (resolved[routeInput], error) { return resolveRoute(ctx, q, r, in) })
	if err != nil {
		return resolution{}, err
	}
	budgets, err := promotion.TryMap(desired.Code.Budgets, func(b Budget) (resolved[admin.BudgetInput], error) {
		return resolveBudget(ctx, q, b, desired, directory, destinations(routes))
	})
	if err != nil {
		return resolution{}, err
	}
	if err := cmp.Or(distinct(accounts), distinct(pools), distinct(budgets)); err != nil {
		return resolution{}, err
	}
	return resolution{accounts: accounts, pools: pools, routes: routes, budgets: budgets}, nil
}

func uuids(declared *map[string]openapi_types.UUID) map[string]string {
	return promotion.MapValues(ptr.Value(declared), openapi_types.UUID.String)
}
