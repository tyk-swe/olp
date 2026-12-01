package quota

import (
	"context"
	"maps"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits"
)

type pendingTracker struct {
	costChecked bool
	costOwners  map[string]bool
	tokenOwners map[string]bool
}

func (p *pendingTracker) checkCost(ctx context.Context, a *Admission, owner string) *fault.Error {
	if p != nil && p.costOwners[owner] {
		return nil
	}
	if err := a.CheckPendingCostAccounting(ctx, owner); err != nil {
		return err
	}
	if p != nil {
		if p.costOwners == nil {
			p.costOwners = map[string]bool{}
		}
		p.costOwners[owner] = true
	}
	return nil
}

func (p *pendingTracker) checkToken(ctx context.Context, a *Admission, owner string) *fault.Error {
	if p != nil && p.tokenOwners[owner] {
		return nil
	}
	if err := a.checkPendingTokenAccounting(ctx, owner); err != nil {
		return err
	}
	if p != nil {
		if p.tokenOwners == nil {
			p.tokenOwners = map[string]bool{}
		}
		p.tokenOwners[owner] = true
	}
	return nil
}

func (p *pendingTracker) markCostChecked(owners []string) {
	if p.costOwners == nil {
		p.costOwners = make(map[string]bool, len(owners))
	}
	for _, owner := range owners {
		p.costOwners[owner] = true
	}
}

func (p *pendingTracker) markTokenChecked(owners []string) {
	if p.tokenOwners == nil {
		p.tokenOwners = make(map[string]bool, len(owners))
	}
	for _, owner := range owners {
		p.tokenOwners[owner] = true
	}
}

func (a *Admission) CheckPendingCostOwners(ctx context.Context, owners []string) *fault.Error {
	unique := uniqueNonEmpty(owners)
	if a == nil || len(unique) == 0 || (a.PendingCostOwnersReady == nil && a.PendingCostAccountingReady == nil) {
		return nil
	}
	check, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	if a.PendingCostOwnersReady != nil {
		if err := a.PendingCostOwnersReady(check, unique); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "cost_accounting_incomplete", "Cost budgets cannot admit work while accounting is incomplete.")
		}
		return nil
	}
	for _, owner := range unique {
		if err := a.PendingCostAccountingReady(check, owner); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "cost_accounting_incomplete", "Cost budgets cannot admit work while accounting is incomplete.")
		}
	}
	return nil
}

func (a *Admission) checkPendingTokenOwners(ctx context.Context, owners []string) *fault.Error {
	unique := uniqueNonEmpty(owners)
	if a == nil || len(unique) == 0 || (a.PendingTokenOwnersReady == nil && a.PendingTokenAccountingReady == nil) {
		return nil
	}
	check, cancel := context.WithTimeout(ctx, ReserveTimeout)
	defer cancel()
	if a.PendingTokenOwnersReady != nil {
		if err := a.PendingTokenOwnersReady(check, unique); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "token_accounting_incomplete", "Token limits cannot admit work while token-consuming retained usage is unresolved.")
		}
		return nil
	}
	for _, owner := range unique {
		if err := a.PendingTokenAccountingReady(check, owner); err != nil {
			return fault.ServerError(http.StatusServiceUnavailable, "token_accounting_incomplete", "Token limits cannot admit work while token-consuming retained usage is unresolved.")
		}
	}
	return nil
}

func endUserRejected(authority *keyauthority.Authority) bool {
	if authority.Policy.EndUserPolicy == nil && authority.ProjectEndUserPolicy == nil {
		return false
	}
	return authority.EndUserDigest == "" ||
		authority.Policy.EndUserPolicy.Blocks(authority.EndUserDigest) ||
		authority.ProjectEndUserPolicy.Blocks(authority.EndUserDigest)
}

func (a *Admission) precheckCallerOwners(ctx context.Context, authority *keyauthority.Authority, route string, tracker *pendingTracker) *fault.Error {
	if !a.Ready() || endUserRejected(authority) {
		return nil
	}
	costOwners, tokenOwners := collectCallerPendingOwners(authority, route)
	if len(costOwners) > 0 {
		if err := a.checkCostAccountingOnce(ctx, &tracker.costChecked); err != nil {
			return err
		}
		if err := a.CheckPendingCostOwners(ctx, costOwners); err != nil {
			return err
		}
		tracker.markCostChecked(costOwners)
	}
	if len(tokenOwners) > 0 {
		if err := a.checkPendingTokenOwners(ctx, tokenOwners); err != nil {
			return err
		}
		tracker.markTokenChecked(tokenOwners)
	}
	return nil
}

func collectCallerPendingOwners(authority *keyauthority.Authority, route string) (costOwners, tokenOwners []string) {
	if agent := authority.DelegationAgentLimits; agent != nil {
		if agent.Limits.TokensPerMinute != nil {
			tokenOwners = append(tokenOwners, agent.ID)
		}
		if agent.Limits.DailyCostLimit != nil || agent.Limits.WeeklyCostLimit != nil || agent.Limits.MonthlyCostLimit != nil {
			costOwners = append(costOwners, agent.ID)
		}
	}
	costOwners = append(costOwners, collectAggregateCostOwners(authority)...)
	if (authority.Policy.EndUserPolicy != nil || authority.ProjectEndUserPolicy != nil) && !endUserRejected(authority) {
		if policy := authority.ProjectEndUserPolicy.Limits(authority.EndUserDigest); policy.Limited() && authority.ProjectID != nil {
			owner := limits.EndUserProjectID(*authority.ProjectID, authority.EndUserDigest)
			if policy.CostBudgeted() {
				costOwners = append(costOwners, owner)
			}
			if policy.TokensPerMinute != nil {
				tokenOwners = append(tokenOwners, owner)
			}
		}
		if policy := authority.Policy.EndUserPolicy.Limits(authority.EndUserDigest); policy.Limited() {
			owner := limits.EndUserKeyID(authority.ID, authority.EndUserDigest)
			if policy.CostBudgeted() {
				costOwners = append(costOwners, owner)
			}
			if policy.TokensPerMinute != nil {
				tokenOwners = append(tokenOwners, owner)
			}
		}
	}
	if route != "" {
		if policy := authority.Policy.RouteLimits[route]; policy.Limited() {
			owner := limits.KeyRouteBudgetID(authority.ID, route)
			if policy.CostBudgeted() {
				costOwners = append(costOwners, owner)
			}
			if policy.TokensPerMinute != nil {
				tokenOwners = append(tokenOwners, owner)
			}
		}
	}
	if authority.BudgetGroupID != nil {
		if authority.BudgetGroupTPM != nil {
			tokenOwners = append(tokenOwners, *authority.BudgetGroupID)
		}
		if authority.BudgetGroupDailyCostLimit != nil || authority.BudgetGroupWeeklyCostLimit != nil || authority.BudgetGroupMonthlyCostLimit != nil {
			costOwners = append(costOwners, *authority.BudgetGroupID)
		}
	}
	if authority.Policy.TokensPerMinute != nil {
		tokenOwners = append(tokenOwners, authority.ID)
	}
	if authority.Policy.DailyCostLimit != nil || authority.Policy.WeeklyCostLimit != nil || authority.Policy.MonthlyCostLimit != nil {
		costOwners = append(costOwners, authority.ID)
	}
	return uniqueNonEmpty(costOwners), uniqueNonEmpty(tokenOwners)
}

func collectAggregateCostOwners(authority *keyauthority.Authority) []string {
	var owners []string
	for _, boundary := range [...]struct {
		level, subject string
		policy         *keyauthority.BudgetPolicy
	}{
		{"installation", authority.InstallationID, authority.InstallationBudget},
		{"organization", ptr.Value(authority.OrganizationID), authority.OrganizationBudget},
		{"project", ptr.Value(authority.ProjectID), authority.ProjectBudget},
	} {
		if boundary.policy.Limited() && boundary.subject != "" {
			owners = append(owners, limits.AggregateBudgetID(boundary.level, boundary.subject))
		}
	}
	if authority.ProjectID != nil {
		labels := authority.BudgetAttribution()
		for _, key := range slices.Sorted(maps.Keys(labels)) {
			value := labels[key]
			if policy, ok := authority.ProjectAttributionBudgets[key][value]; ok && policy.Limited() {
				owners = append(owners, limits.AttributionBudgetID(*authority.ProjectID, key, value))
			}
		}
	}
	return owners
}

func uniqueNonEmpty(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}
