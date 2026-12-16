package pinned

import (
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type Operation struct {
	Use       RetainedUse
	Tokenless bool
	Metered   bool
}

type AdmissionPlan struct {
	Attempt routing.Attempt
	Free    bool
}

func OperationForAction(action string) Operation {
	switch action {
	case "list", "get", "delete", "cancel", "content":
		return Operation{Use: RetainedHousekeeping}
	default:
		return Operation{Use: RetainedNewWork}
	}
}

func (p AdmissionPlan) Authority(authority keyauthority.Authority, costExempt bool) keyauthority.Authority {
	if p.Free {
		return authority.WithoutLimits(keyauthority.Tokens | keyauthority.Budgets)
	}
	if costExempt {
		return authority.WithoutLimits(keyauthority.Budgets)
	}
	return authority
}

type Pricing struct {
	Inputs    *signals.Inputs
	StartedAt time.Time
	Operation string
}

func (p *Binding) Plan(pricing Pricing, use RetainedUse, bounds func(routing.Attempt) quota.Bounds) (AdmissionPlan, *fault.Error) {
	if pricing.stale() {
		return AdmissionPlan{}, stalePricing()
	}
	attempt := p.Attempt
	attempt.Price = pricing.Inputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, pricing.Operation, pricing.StartedAt)
	attempt.Discount = pricing.Inputs.Discount(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, pricing.StartedAt)
	if use != RetainedHousekeeping {
		return AdmissionPlan{Attempt: attempt}, nil
	}
	estimate := bounds(attempt)
	return AdmissionPlan{Attempt: attempt, Free: estimate.Cost.IsZero() && estimate.Charge.IsZero()}, nil
}

func (p Pricing) stale() bool {
	return p.Inputs == nil || p.StartedAt.Sub(p.Inputs.RefreshedAt()) > signals.PerformanceMaxAge
}

func stalePricing() *fault.Error {
	return fault.ServerError(http.StatusServiceUnavailable, "pricing_unavailable", "Current resource pricing is unavailable; retry shortly.")
}

func (p *Binding) ControlPolicy(pricing Pricing, card *rates.RoutingCardRevision) *fault.Error {
	if p.Provider.CredentialSource == "caller" {
		return fault.PolicyUnavailable("unsupported_provider_credentials", "Agent resources require managed provider credentials.")
	}
	if pricing.stale() {
		return stalePricing()
	}
	if card != nil || p.Attempt.Price != nil || pricing.Inputs.Price(string(p.Provider.Kind), p.Provider.ID, p.Provider.VendorID, p.Model, pricing.Operation, pricing.StartedAt) != nil {
		return fault.PolicyUnavailable("unsupported_pricing", "Agent resource control does not support priced execution. Use an unpriced resource route.")
	}
	return nil
}

func (p *Binding) Supply(free bool) (*routing.Provider, *routing.Slot) {
	if !free {
		return &p.Provider, &p.Slot
	}
	copyProvider := p.Provider
	copyProvider.SharedTokenQuotas = nil
	copySlot := p.Slot
	copySlot.TokensPerMinute = nil
	copySlot.InputTokensPerMinute = nil
	copySlot.OutputTokensPerMinute = nil
	if p.Provider.Limits != nil {
		copyLimits := *p.Provider.Limits
		copyLimits.TokensPerMinute = nil
		copyLimits.InputTokensPerMinute = nil
		copyLimits.OutputTokensPerMinute = nil
		copyProvider.Limits = &copyLimits
	}
	return &copyProvider, &copySlot
}
