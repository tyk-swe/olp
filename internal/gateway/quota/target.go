package quota

import (
	"context"
	"errors"
	"log/slog"
	"time"

	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/routing"
)

func NeedsCallerTokenEstimate(authority *keyauthority.Authority, route string) bool {
	if authority == nil {
		return false
	}
	if authority.Policy.TokensPerMinute != nil {
		return true
	}
	if authority.BudgetGroup.ID != nil && authority.BudgetGroup.Limits.TokensPerMinute != nil {
		return true
	}
	if authority.DelegationAgentLimits != nil && authority.DelegationAgentLimits.Limits.TokensPerMinute != nil {
		return true
	}
	if route != "" {
		if rl, ok := authority.Policy.RouteLimits[route]; ok && rl.TokensPerMinute != nil {
			return true
		}
	}
	hasEndUserTPM := func(p *keyauthority.EndUserPolicy) bool {
		if p == nil {
			return false
		}
		if p.Defaults.TokensPerMinute != nil {
			return true
		}
		if authority.EndUserDigest != "" {
			if ov, ok := p.Overrides[authority.EndUserDigest]; ok && ov.TokensPerMinute != nil {
				return true
			}
		}
		return false
	}
	return hasEndUserTPM(authority.Policy.EndUserPolicy) || hasEndUserTPM(authority.ProjectEndUserPolicy)
}

type TargetRefusal struct {
	Quota      string
	Dimension  limits.Dimension
	RetryAfter time.Duration
}

func (a *Admission) Reserve(ctx context.Context, request admission.Request) (*admission.Lease, error) {
	return a.limiter.Reserve(ctx, request)
}

func (a *Admission) ReserveAll(ctx context.Context, requests []admission.Request) ([]*admission.Lease, int, error) {
	return a.limiter.ReserveAll(ctx, requests)
}

func (a *Admission) InstallSnapshots(ctx context.Context, snapshots []limits.Snapshot) error {
	if !a.Ready() {
		return nil
	}
	return a.limiter.InstallSnapshots(ctx, snapshots)
}

func (a *Admission) Fleet() *fleet.State {
	if !a.Ready() {
		return nil
	}
	return a.fleet
}

// TargetReservation holds what one attempt reserved on its provider.
type TargetReservation struct {
	connection *admission.Lease
	slot       *admission.Lease
	shared     *admission.Lease
	log        *slog.Logger
}

// Settle reconciles and releases every lease once the attempt has ended.
func (t *TargetReservation) Settle(ctx context.Context, dispatched bool, usage *admission.TokenUsage) {
	if t == nil {
		return
	}
	settleLeases(ctx, dispatched, usage, t.log, t.shared, t.connection, t.slot)
}

func quotaRequest(lookup string, rate admission.RateLimits, ttl time.Duration) admission.Request {
	return admission.Request{Lookup: lookup, LeaseTTL: ttl, Rate: rate}
}

func connectionRequest(provider *routing.Provider, demand TokenDemand, ttl time.Duration, priority string) admission.Request {
	if provider.Limits == nil {
		return admission.Request{}
	}
	return quotaRequest(limits.ConnectionLookup(provider.ID), admission.RateLimits{
		RequestsPerMinute: provider.Limits.RequestsPerMinute, TokensPerMinute: provider.Limits.TokensPerMinute,
		InputTokensPerMinute: provider.Limits.InputTokensPerMinute, OutputTokensPerMinute: provider.Limits.OutputTokensPerMinute,
		MaxConcurrency: provider.Limits.MaxConcurrency,
		Tokens:         demand.Total, InputTokens: demand.Input, OutputTokens: demand.Output,
		Share: share(provider.Limits.Supply, priority),
	}, ttl)
}

func slotRequest(slot *routing.Slot, demand TokenDemand, ttl time.Duration, priority string) admission.Request {
	return quotaRequest(limits.SlotLookup(slot.ID), admission.RateLimits{
		RequestsPerMinute: slot.RequestsPerMinute, TokensPerMinute: slot.TokensPerMinute,
		InputTokensPerMinute: slot.InputTokensPerMinute, OutputTokensPerMinute: slot.OutputTokensPerMinute,
		MaxConcurrency: slot.MaxConcurrency,
		Tokens:         demand.Total, InputTokens: demand.Input, OutputTokens: demand.Output,
		Share: share(slot.Supply, priority),
	}, ttl)
}

// ReserveTarget admits one attempt against the provider connection quota and
// then the credential slot quota. It returns the reservation the attempt must
// settle, or a rejection to record as a failed attempt, or skip when a quota
// is configured but cannot be consulted: an unmeterable target is passed over
// so a sibling can serve, never used unmetered.
func (a *Admission) ReserveTarget(ctx context.Context, provider *routing.Provider, slot *routing.Slot, demand TokenDemand, ttl time.Duration, priority string, model string, generation int64) (reservation *TargetReservation, rejection *TargetRefusal, skip bool) {
	var tokenOwners []string
	if provider.Limits.TokenLimited() {
		tokenOwners = append(tokenOwners, provider.ID)
	}
	if slot.TokenLimited() {
		tokenOwners = append(tokenOwners, slot.ID)
	}
	if len(tokenOwners) > 0 && a.checkPendingTokenOwners(ctx, tokenOwners) != nil {
		return nil, nil, true
	}
	assignment, shared := sharedQuotaFor(provider, model)
	var group admission.Request
	if shared {
		group = sharedRequest(assignment, generation, demand, ttl)
	}
	connection := connectionRequest(provider, demand, ttl, priority)
	credential := slotRequest(slot, demand, ttl, priority)
	if !group.HasHardLimits() && !connection.HasHardLimits() && !credential.HasHardLimits() {
		return nil, nil, false
	}
	if !a.Ready() {
		a.Logger().Warn("skipping target with unenforceable quotas", "provider_id", provider.ID, "slot_id", slot.ID)
		return nil, nil, true
	}
	reservation = &TargetReservation{log: a.Logger()}
	type targetStep struct {
		request admission.Request
		lease   **admission.Lease
		quota   string
	}
	var active []targetStep
	for _, step := range [...]targetStep{{group, &reservation.shared, SharedGroup}, {connection, &reservation.connection, Connection}, {credential, &reservation.slot, Slot}} {
		if step.request.HasHardLimits() {
			active = append(active, step)
		}
	}
	requests := make([]admission.Request, len(active))
	for i, step := range active {
		requests[i] = step.request
	}
	decision, cancel := context.WithTimeout(ctx, ReserveTimeout)
	leases, failIdx, err := a.limiter.ReserveAll(decision, requests)
	cancel()
	if err != nil {
		if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
			return nil, &TargetRefusal{Quota: active[failIdx].quota, Dimension: exceeded.Dimension, RetryAfter: retryHint(exceeded.Dimension, exceeded.RetryAfter)}, false
		}
		a.Logger().Warn("skipping target with unenforceable quotas", "provider_id", provider.ID, "slot_id", slot.ID, "error", err.Error())
		return nil, nil, true
	}
	for i, step := range active {
		*step.lease = leases[i]
	}
	return reservation, nil, false
}

func settleLeases(ctx context.Context, dispatched bool, usage *admission.TokenUsage, log *slog.Logger, leases ...*admission.Lease) {
	if dispatched {
		if err := admission.SettleUsageAll(ctx, usage, leases...); err != nil {
			log.Warn("limit reservation settlement failed", "error", err.Error())
		}
		return
	}
	if err := admission.RefundAll(ctx, leases...); err != nil {
		log.Warn("limit reservation refund failed", "error", err.Error())
	}
}

// maxEstimate is the largest integer the limiter can store.
