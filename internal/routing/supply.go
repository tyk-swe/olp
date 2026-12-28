package routing

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/priority"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

// Requests are normal unless their key or caller says otherwise; the
// gateway's own traffic is low.
const (
	PriorityNormal = "normal"
	PriorityLow    = "low"
)

// Supply holds the controls a connection or credential slot quota declares
// beyond its windows: spend caps, and per-priority shares of the quota that
// apply once its use crosses the saturation threshold.
type Supply struct {
	DailyCostLimit    *string `json:"daily_cost_limit,omitempty"`
	MonthlyCostLimit  *string `json:"monthly_cost_limit,omitempty"`
	PriorityShares    *Shares `json:"priority_shares,omitempty"`
	SaturationPercent *int64  `json:"saturation_percent,omitempty"`
}

// Shares are the percentages of a quota each priority keeps once the quota
// is saturated. They sum to 100.
type Shares struct {
	Critical int64 `json:"critical"`
	High     int64 `json:"high"`
	Normal   int64 `json:"normal"`
	Low      int64 `json:"low"`
}

// Of returns the share of one priority, or the normal share for an unknown
// class.
func (s Shares) Of(class string) int64 {
	switch priority.Rank(class) {
	case priority.Critical:
		return s.Critical
	case priority.High:
		return s.High
	case priority.Low:
		return s.Low
	}
	return s.Normal
}

const UnboundedWorkBudget = "unbounded_work_budget"

type WorkLimits struct {
	Tokens, Costs bool
	NamedBudget   *CostLimits
}

func (c *CostLimits) limited() bool {
	return c != nil && (c.DailyCostLimit != nil || c.MonthlyCostLimit != nil)
}

func SupplyCostLimited(route *Route, provider *Provider, slots []Slot) bool {
	return route != nil && route.Budget.limited() ||
		provider != nil && provider.supply().Costs() != nil ||
		slices.ContainsFunc(slots, func(slot Slot) bool { return slot.Costs() != nil })
}

func (l WorkLimits) CheckUnbounded(route *Route, provider *Provider, model string, slots []Slot, callerCostExempt bool) *Incompatibility {
	exempt := callerCostExempt && (provider == nil || provider.CredentialSource == "caller")
	_, _, shared := provider.SharedTokenQuotaFor(model)
	if l.Tokens || shared || provider != nil && provider.Limits.TokenLimited() ||
		slices.ContainsFunc(slots, func(slot Slot) bool { return slot.TokenLimited() }) ||
		!exempt && (l.Costs || l.NamedBudget.limited() || SupplyCostLimited(route, provider, slots)) {
		return &Incompatibility{Code: UnboundedWorkBudget, Field: "/limits", Requirement: "bounded_provider_work", Message: "Decisions cannot enforce token or cost budgets."}
	}
	return nil
}

// Costs returns the spend caps, or nil when neither is declared.
func (s Supply) Costs() *CostLimits {
	if s.DailyCostLimit == nil && s.MonthlyCostLimit == nil {
		return nil
	}
	return &CostLimits{DailyCostLimit: s.DailyCostLimit, MonthlyCostLimit: s.MonthlyCostLimit}
}

// Shared reports whether the quota divides itself among priorities.
func (s Supply) Shared() bool { return s.PriorityShares != nil }

func (s Supply) Validate(field string) error {
	if costs := s.Costs(); costs != nil {
		if err := costs.Validate(field); err != nil {
			return err
		}
	}
	if (s.PriorityShares == nil) != (s.SaturationPercent == nil) {
		return invalidValue(field+".priority_shares", "Declare priority_shares and saturation_percent together.")
	}
	if s.PriorityShares == nil {
		return nil
	}
	shares := s.PriorityShares
	total := int64(0)
	for _, share := range []int64{shares.Critical, shares.High, shares.Normal, shares.Low} {
		if share < 0 || share > 100 {
			return invalidValue(field+".priority_shares", "Use shares from 0 to 100 percent.")
		}
		total += share
	}
	if total != 100 {
		return invalidValue(field+".priority_shares", "Use shares that sum to 100 percent.")
	}
	if *s.SaturationPercent < 1 || *s.SaturationPercent > 100 {
		return invalidValue(field+".saturation_percent", "Use a saturation threshold from 1 to 100 percent.")
	}
	return nil
}

// SupplyQuery names the live state a plan needs: the headroom of credential
// slots a capacity plan orders, and the spend of capped connections, slots
// and the route.
type SupplyQuery struct {
	Slots []SupplySlot
	Caps  []SpendCap
}

// SupplySlot is a credential slot serving one model, together with its
// connection, whose windows and the model's shared token quota bound the
// slot's headroom too.
type SupplySlot struct {
	Provider *Provider
	Slot     Slot
	Model    string
}

// SpendCap is a cost-capped owner: a connection, credential slot or route.
type SpendCap struct {
	OwnerID string
	Limits  CostLimits
}

func (q SupplyQuery) empty() bool { return len(q.Slots) == 0 && len(q.Caps) == 0 }

// SupplyReader reads the live state a SupplyQuery asks for.
type SupplyReader interface {
	ReadSupply(ctx context.Context, query SupplyQuery) *SupplyState
}

// SupplyState is the live capacity and spend state the gateway reads for one
// request, in one round trip. An absent entry is unknown.
type SupplyState struct {
	// Headroom maps a credential slot serving a model to the smallest remaining
	// fraction of the request, token and concurrency windows of the slot, its
	// connection and the model's shared token quota.
	Headroom map[SlotModel]float64
	// Spend maps a capped owner ID to whether its caps still allow spending.
	Spend map[string]Spend
	// SpendRetryAfter maps an exhausted capped owner ID to the duration until
	// its spend cap resets or clears.
	SpendRetryAfter map[string]time.Duration
}

// SlotModel is a credential slot serving one upstream model.
type SlotModel struct{ Slot, Model string }

type Spend uint8

const (
	// SpendUnknown is a missing or malformed snapshot, which skips the owner.
	SpendUnknown Spend = iota
	SpendAvailable
	SpendExhausted
)

func (s *SupplyState) headroom(slotID, model string) (float64, bool) {
	if s == nil {
		return 0, false
	}
	fraction, ok := s.Headroom[SlotModel{slotID, model}]
	return fraction, ok
}

// spendReason names why a capped owner may not spend, or "" when it may.
func (s *SupplyState) spendReason(ownerID, kind string) string {
	spend := SpendUnknown
	if s != nil {
		spend = s.Spend[ownerID]
	}
	switch spend {
	case SpendAvailable:
		return ""
	case SpendExhausted:
		return kind + "_budget_exhausted"
	}
	return kind + "_budget_unavailable"
}

func (s *SupplyState) spendRetryAfter(ownerID string) time.Duration {
	if s == nil {
		return 0
	}
	return s.SpendRetryAfter[ownerID]
}

// BudgetReason reports whether a plan reason is a supply-side spend cap, which
// can start a budget fallback.
func BudgetReason(reason string) bool {
	switch reason {
	case "connection_budget_exhausted", "slot_budget_exhausted", "route_budget_exhausted",
		"connection_budget_unavailable", "slot_budget_unavailable", "route_budget_unavailable":
		return true
	}
	return false
}

// supplyQuery collects what the plan needs to read: the slots of eligible
// targets when the strategy orders by capacity, and every applicable cap.
func supplyQuery(route Route, rows []rankedCandidate, capacity bool) SupplyQuery {
	var query SupplyQuery
	if route.Budget != nil && !route.CallerCostExempt {
		query.Caps = append(query.Caps, SpendCap{OwnerID: route.ID, Limits: route.Budget.clone()})
	}
	var seen map[string]bool
	for i := range rows {
		row := &rows[i]
		if !row.decision.Eligible && !row.allowed {
			continue
		}
		provider := row.provider
		if !route.CallerCostExempt {
			if costs := provider.supply().Costs(); costs != nil {
				if seen == nil {
					seen = make(map[string]bool, len(rows))
				}
				if !seen[provider.ID] {
					seen[provider.ID] = true
					query.Caps = append(query.Caps, SpendCap{OwnerID: provider.ID, Limits: costs.clone()})
				}
			}
		}
		var providerCopy *Provider
		if capacity && row.decision.Eligible && len(row.slots) > 0 {
			// Detach published state once per candidate before calling the supply reader.
			providerCopy = new(cloneProvider(provider))
		}
		for _, slot := range row.slots {
			if !route.CallerCostExempt {
				if costs := slot.Costs(); costs != nil {
					if seen == nil {
						seen = make(map[string]bool, len(rows))
					}
					if !seen[slot.ID] {
						seen[slot.ID] = true
						query.Caps = append(query.Caps, SpendCap{OwnerID: slot.ID, Limits: costs.clone()})
					}
				}
			}
			if providerCopy != nil {
				query.Slots = append(query.Slots, SupplySlot{Provider: providerCopy, Slot: cloneSlot(slot), Model: row.attempt.UpstreamModel})
			}
		}
	}
	return query
}

func (p Provider) supply() Supply {
	if p.Limits == nil {
		return Supply{}
	}
	return p.Limits.Supply
}

// applySupply removes capped owners that may not spend and records each
// candidate's best known slot headroom. A route that may not spend removes
// every candidate.
func applySupply(route Route, rows []rankedCandidate, state *SupplyState) {
	routeReason := ""
	var routeRetryAfter time.Duration
	if route.Budget != nil && !route.CallerCostExempt {
		routeReason = state.spendReason(route.ID, "route")
		if routeReason == "route_budget_exhausted" {
			routeRetryAfter = state.spendRetryAfter(route.ID)
		}
	}
	for i := range rows {
		row := &rows[i]
		if !row.decision.Eligible && !row.allowed {
			continue
		}
		reason := routeReason
		retryAfter := routeRetryAfter
		provider := row.provider
		if !route.CallerCostExempt && reason == "" && provider.supply().Costs() != nil {
			reason = state.spendReason(row.attempt.ProviderID, "connection")
			if reason == "connection_budget_exhausted" {
				retryAfter = state.spendRetryAfter(row.attempt.ProviderID)
			}
		}
		if !route.CallerCostExempt && reason == "" && len(row.slots) > 0 {
			skippedBeforeSpend := len(row.skipped)
			var slotRetryAfter time.Duration
			row.slots = slices.DeleteFunc(row.slots, func(slot Slot) bool {
				if slot.Costs() == nil {
					return false
				}
				if why := state.spendReason(slot.ID, "slot"); why != "" {
					row.skipped = append(row.skipped, skippedSlot{id: slot.ID, reason: why})
					if why == "slot_budget_exhausted" {
						if d := state.spendRetryAfter(slot.ID); d > 0 && (slotRetryAfter == 0 || d < slotRetryAfter) {
							slotRetryAfter = d
						}
					}
					return true
				}
				return false
			})
			if len(row.slots) == 0 {
				reason = row.skipped[skippedBeforeSpend].reason
				if reason == "slot_budget_exhausted" {
					retryAfter = slotRetryAfter
				}
			}
		}
		if row.allowed {
			row.allowed = reason == ""
			continue
		}
		if reason != "" {
			row.decision.Eligible, row.decision.Reason = false, &reason
			row.decision.RetryAfter = retryAfter
			continue
		}
		for _, slot := range row.slots {
			if fraction, ok := state.headroom(slot.ID, row.attempt.UpstreamModel); ok && (row.decision.Headroom == nil || fraction > *row.decision.Headroom) {
				row.decision.Headroom = &fraction
			}
		}
	}
}

// OrderSlots orders a target's credential slots for the capacity strategy:
// by slot priority, then by remaining headroom, with slots of unknown headroom
// after known ones. The sort is stable, so rendezvous order breaks ties.
func OrderSlots(slots []Slot, model string, state *SupplyState) {
	slices.SortStableFunc(slots, func(a, b Slot) int {
		if order := cmp.Compare(a.Priority, b.Priority); order != 0 {
			return order
		}
		ah, aok := state.headroom(a.ID, model)
		bh, bok := state.headroom(b.ID, model)
		return compareKnown(ah, aok, bh, bok)
	})
}

// compareKnown orders known values before unknown ones and larger before
// smaller.
func compareKnown(a float64, aKnown bool, b float64, bKnown bool) int {
	switch {
	case aKnown != bKnown:
		if aKnown {
			return -1
		}
		return 1
	case !aKnown:
		return 0
	}
	return cmp.Compare(b, a)
}

func slotIDs(slots []Slot) []string {
	ids := make([]string, len(slots))
	for i, slot := range slots {
		ids[i] = slot.ID
	}
	return ids
}

// ArrangeSlots keeps the slots an attempt's plan left it, in the plan's order.
func ArrangeSlots(slots []Slot, order []string) []Slot {
	arranged := make([]Slot, 0, len(order))
	if len(order) == 0 {
		return arranged
	}
	if len(slots) <= 8 {
		for _, id := range order {
			if i := slices.IndexFunc(slots, func(slot Slot) bool { return slot.ID == id }); i >= 0 {
				arranged = append(arranged, slots[i])
			}
		}
		return arranged
	}
	index := make(map[string]int, len(slots))
	for i, slot := range slots {
		if _, exists := index[slot.ID]; !exists {
			index[slot.ID] = i
		}
	}
	for _, id := range order {
		if i, ok := index[id]; ok {
			arranged = append(arranged, slots[i])
		}
	}
	return arranged
}

func (l CostLimits) clone() CostLimits {
	return CostLimits{DailyCostLimit: ptr.Clone(l.DailyCostLimit), MonthlyCostLimit: ptr.Clone(l.MonthlyCostLimit)}
}
