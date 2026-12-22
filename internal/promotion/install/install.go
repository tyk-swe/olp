package install

import (
	"context"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/mfa"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects/settings"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

const mfaDetail = "Change the local sign-in policy; factors, challenges and recovery codes remain installation-local."

type Settings struct {
	TimeZone        *string
	Budget          *authority.BudgetPolicy
	RequireLocalMFA *bool
}

type Fragment struct {
	BudgetTimeZone     nullable.Nullable[string]
	InstallationBudget nullable.Nullable[contract.BudgetPolicy]
	RequireLocalMfa    nullable.Nullable[bool]
}

func Parse(document contract.ConfigurationDocument) (Settings, error) {
	zone, err := parseTimeZone(document.BudgetTimeZone)
	if err != nil {
		return Settings{}, err
	}
	budget, err := parseBudget(document.InstallationBudget)
	if err != nil {
		return Settings{}, err
	}
	return Settings{TimeZone: zone, Budget: budget, RequireLocalMFA: httpkit.Pointer(document.RequireLocalMfa)}, nil
}

func Read(ctx context.Context, q database.Queryer) (Settings, error) {
	zone, err := settings.ReadBudgetTimeZone(ctx, q)
	if err != nil {
		return Settings{}, err
	}
	budget, err := settings.ReadInstallationBudget(ctx, q)
	if err != nil {
		return Settings{}, err
	}
	required, err := mfa.ReadLocalMFARequired(ctx, q)
	if err != nil {
		return Settings{}, err
	}
	return Settings{TimeZone: &zone, Budget: normalizeBudget(budget), RequireLocalMFA: &required}, nil
}

func Render(current Settings) (Fragment, error) {
	budget, err := renderBudget(current.Budget)
	if err != nil {
		return Fragment{}, err
	}
	return Fragment{
		BudgetTimeZone:     httpkit.Nullable(current.TimeZone),
		InstallationBudget: budget,
		RequireLocalMfa:    httpkit.Nullable(current.RequireLocalMFA),
	}, nil
}

func Planner(desired Settings) promotion.Planner {
	return promotion.Planner{Plan: func(ctx context.Context, q database.Queryer, _ promotion.Directory) ([]promotion.Item, error) {
		current, err := Read(ctx, q)
		if err != nil {
			return nil, err
		}
		var items []promotion.Item
		items = appendSetting(items, contract.ConfigurationPlanItemKindBudgetTimeZone, desired.TimeZone, current.TimeZone, "")
		items = appendSetting(items, contract.ConfigurationPlanItemKindInstallationBudget, desired.Budget, current.Budget, "")
		items = appendSetting(items, contract.ConfigurationPlanItemKindRequireLocalMfa, desired.RequireLocalMFA, current.RequireLocalMFA, mfaDetail)
		return items, nil
	}}
}

func appendSetting[T any](items []promotion.Item, kind contract.ConfigurationPlanItemKind, desired, current *T, detail string) []promotion.Item {
	if desired == nil {
		return items
	}
	action := contract.ConfigurationPlanItemActionReplace
	if reflect.DeepEqual(desired, current) {
		action = contract.ConfigurationPlanItemActionReuse
	}
	return append(items, promotion.Item{Kind: kind, Key: string(kind), Action: action, Detail: detail})
}

func MFAApplier(desired Settings) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		if desired.RequireLocalMFA == nil {
			return nil
		}
		return settings.SetLocalMFARequired(ctx, tx, p, *desired.RequireLocalMFA)
	})
}

func BudgetApplier(desired Settings) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		if err := settings.ApplyBudgetTimeZone(ctx, tx, p, desired.TimeZone); err != nil {
			return release.Changes{}, err
		}
		changed, err := settings.ApplyInstallationBudget(ctx, tx, p, desired.Budget)
		return release.Changes{Authority: changed}, err
	}
}

func parseTimeZone(value nullable.Nullable[string]) (*string, error) {
	zone := httpkit.Pointer(value)
	if zone == nil {
		return nil, nil
	}
	if err := settings.ValidateBudgetTimeZone(*zone); err != nil {
		return nil, problem.Invalid("budget_time_zone", "Use a supported IANA time zone.")
	}
	return zone, nil
}

func parseBudget(value nullable.Nullable[contract.BudgetPolicy]) (*authority.BudgetPolicy, error) {
	policy, err := promotion.ConvertPresent[authority.BudgetPolicy](value)
	if err != nil || policy == nil {
		return nil, err
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return nil, err
	}
	return normalizeBudget(normalized), nil
}

func renderBudget(policy *authority.BudgetPolicy) (nullable.Nullable[contract.BudgetPolicy], error) {
	if policy == nil {
		return nullable.NewNullNullable[contract.BudgetPolicy](), nil
	}
	budget, err := promotion.Convert[contract.BudgetPolicy](policy)
	if err != nil {
		return nil, err
	}
	return nullable.NewNullableWithValue(budget), nil
}

func normalizeBudget(policy *authority.BudgetPolicy) *authority.BudgetPolicy {
	if normalized := authority.NormalizedBudget(policy); normalized != nil {
		return normalized
	}
	return &authority.BudgetPolicy{}
}
