package installation

import (
	"context"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/settings"
)

type Settings struct {
	TimeZone        *string
	Budget          *keyauthority.BudgetPolicy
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
	return Settings{TimeZone: zone, Budget: budget, RequireLocalMFA: promotion.Pointer(document.RequireLocalMfa)}, nil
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
	required, err := identity.ReadLocalMFARequired(ctx, q)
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
		BudgetTimeZone:     promotion.Nullable(current.TimeZone),
		InstallationBudget: budget,
		RequireLocalMfa:    promotion.Nullable(current.RequireLocalMFA),
	}, nil
}

func parseTimeZone(value nullable.Nullable[string]) (*string, error) {
	zone := promotion.Pointer(value)
	if zone == nil {
		return nil, nil
	}
	if err := settings.ValidateBudgetTimeZone(*zone); err != nil {
		return nil, problem.Invalid("budget_time_zone", "Use a supported IANA time zone.")
	}
	return zone, nil
}

func parseBudget(value nullable.Nullable[contract.BudgetPolicy]) (*keyauthority.BudgetPolicy, error) {
	budget, ok := promotion.Present(value)
	if !ok {
		return nil, nil
	}
	policy, err := promotion.Convert[keyauthority.BudgetPolicy](budget)
	if err != nil {
		return nil, err
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return nil, err
	}
	return normalizeBudget(normalized), nil
}

func renderBudget(policy *keyauthority.BudgetPolicy) (nullable.Nullable[contract.BudgetPolicy], error) {
	if policy == nil {
		return nullable.NewNullNullable[contract.BudgetPolicy](), nil
	}
	budget, err := promotion.Convert[contract.BudgetPolicy](policy)
	if err != nil {
		return nil, err
	}
	return nullable.NewNullableWithValue(budget), nil
}

func normalizeBudget(policy *keyauthority.BudgetPolicy) *keyauthority.BudgetPolicy {
	if normalized := keyauthority.NormalizedBudget(policy); normalized != nil {
		return normalized
	}
	return &keyauthority.BudgetPolicy{}
}
