package quota

import (
	"context"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/gateway/fault"
)

type pendingTracker struct {
	costChecked bool
	costOwners  []string
	tokenOwners []string
}

func (p *pendingTracker) checkBoundary(ctx context.Context, a *Admission, boundary callerBoundary) *fault.Error {
	if boundary.tokenFirst {
		if failure := p.checkToken(ctx, a, boundary.tokenOwner); failure != nil {
			return failure
		}
	}
	if boundary.costBudgeted {
		if failure := a.checkCostAccountingOnce(ctx, &p.costChecked); failure != nil {
			return failure
		}
		owner := boundary.costOwner
		if !boundary.missingSequentialOwner && owner != "" && !slices.Contains(p.costOwners, owner) {
			if failure := a.CheckPendingCostAccounting(ctx, owner); failure != nil {
				return failure
			}
			p.costOwners = append(p.costOwners, owner)
		}
	}
	if !boundary.tokenFirst {
		return p.checkToken(ctx, a, boundary.tokenOwner)
	}
	return nil
}

func (p *pendingTracker) checkToken(ctx context.Context, a *Admission, owner string) *fault.Error {
	if owner == "" || slices.Contains(p.tokenOwners, owner) {
		return nil
	}
	if failure := a.checkPendingTokenOwners(ctx, []string{owner}); failure != nil {
		return failure
	}
	p.tokenOwners = append(p.tokenOwners, owner)
	return nil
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

func (a *Admission) precheckCallerOwners(ctx context.Context, boundaries []callerBoundary, tracker *pendingTracker) *fault.Error {
	var costOwners, tokenOwners []string
	for _, boundary := range boundaries {
		if boundary.endUserFailure != nil {
			return nil
		}
		if boundary.skipOwnerPrecheck || boundary.missingSequentialOwner {
			continue
		}
		if boundary.costOwner != "" {
			costOwners = append(costOwners, boundary.costOwner)
		}
		if boundary.tokenOwner != "" {
			tokenOwners = append(tokenOwners, boundary.tokenOwner)
		}
	}
	if len(costOwners) > 0 {
		if err := a.checkCostAccountingOnce(ctx, &tracker.costChecked); err != nil {
			return err
		}
		if err := a.CheckPendingCostOwners(ctx, costOwners); err != nil {
			return err
		}
		tracker.costOwners = costOwners
	}
	if err := a.checkPendingTokenOwners(ctx, tokenOwners); err != nil {
		return err
	}
	tracker.tokenOwners = tokenOwners
	return nil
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
