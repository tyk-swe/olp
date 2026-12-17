package routing

import (
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type candidateEvaluator struct {
	source      selectionSource
	route       Route
	routeID     uuid.UUID
	operation   string
	surface     string
	mode        string
	affinity    []byte
	policy      EffectivePolicy
	chosen      selection
	options     Options
	now         time.Time
	lazyPrepare bool
}

// evaluateCandidates preserves admission order: published eligibility and
// source constraints precede preparation, then effective request constraints.
func evaluateCandidates(eval candidateEvaluator) ([]rankedCandidate, error) {
	if eval.now.IsZero() {
		eval.now = time.Now()
	}
	routeID, e := eval.route.routingUUID.resolve(eval.route.RoutingID)
	if e != nil {
		return nil, &SelectionError{Code: NoEligibleTargets}
	}
	eval.routeID = routeID
	rows := make([]rankedCandidate, 0, len(eval.route.Targets))
	for _, target := range eval.route.Targets {
		rows = append(rows, eval.evaluate(target))
	}
	return rows, nil
}

func (e candidateEvaluator) evaluate(target Target) rankedCandidate {
	provider, exists := e.source.lookupProvider(target.ProviderID)
	metadata, _ := provider.lookupMetadata(target.ProviderModel)
	row := rankedCandidate{provider: provider, target: target, metadata: metadata, decision: Decision{TargetID: target.ID, ProviderID: target.ProviderID, UpstreamModel: target.ProviderModel, Priority: target.Priority, Strategy: e.policy.Strategy, Shadow: target.Shadow != nil}, order: len(e.policy.Preferences.Order), shadow: target.Shadow != nil}
	if e.chosen.selector != nil && !row.shadow {
		row.decision.Selector = new(e.chosen.selector.ID)
	}
	row.decision.Unhealthy = e.options.Unhealthy != nil && e.options.Unhealthy(target.ProviderID)
	if provider.VendorID != "" {
		row.decision.VendorID = new(provider.VendorID)
	}
	connectionRegion := provider.CloudRegion
	if connectionRegion == "" && metadata.Region != nil {
		connectionRegion = *metadata.Region
	}
	if e.options.Region != "" && connectionRegion != e.options.Region {
		row.locality = 1
	}
	row.decision.MetadataObservedAt = ptr.Clone(metadata.ObservedAt)
	row.decision.ContextLength = ptr.Clone(metadata.ContextLength)
	row.decision.MaxOutputTokens = ptr.Clone(metadata.MaxOutputTokens)
	demand := e.options.TokenDemand
	if e.options.Demand != nil && (!e.options.Live || e.options.EstimateCost || metadata.ContextLength != nil || metadata.MaxOutputTokens != nil) {
		demand = e.options.Demand(cloneTarget(target))
	}
	row.recordDemand(demand)
	row.decision.Price = e.options.Inputs.Price(string(provider.Kind), provider.ID, provider.VendorID, target.ProviderModel, e.operation, e.now)
	discount := e.options.Inputs.Discount(string(provider.Kind), provider.ID, provider.VendorID, e.now)
	row.decision.MaxCost = ptr.Clone(e.policy.MaxCost)
	row.decision.Performance = e.options.Inputs.Metrics(provider.ID, target.ProviderModel, e.operation, e.mode, e.now)
	targetID, err := target.routingUUID.resolve(target.RoutingID)
	pricing := e.options.Pricing
	if !pricing.Known() && !e.lazyPrepare {
		pricing = demand.exposure(e.operation)
	}
	row.attempt = Attempt{
		TargetID: target.ID, ProviderID: target.ProviderID, ProviderRevisionID: provider.RevisionID,
		ProviderKind: string(provider.Kind), UpstreamModel: target.ProviderModel, VendorID: provider.VendorID,
		Timeout: time.Duration(target.Timeout) * time.Millisecond, Priority: target.Priority,
		Score:    Score(e.routeID, targetID, target.Weight, e.operation, e.surface, e.mode, e.affinity),
		Strategy: e.policy.Strategy, PolicyDigest: e.policy.Digest, Performance: row.decision.Performance,
		Price: row.decision.Price, Discount: discount, Pricing: pricing,
	}
	reason := e.qualify(&row, provider, exists, target, metadata, demand)
	if err != nil {
		reason = "target_unknown"
	}
	if reason != "" {
		row.decision.Reason = &reason
	} else {
		row.decision.Eligible = true
	}
	perf := row.decision.Performance
	if e.policy.Strategy == strategyLatency && e.policy.Preferences.PreferredMaxLatencyMS != nil && (perf == nil || perf.LatencyMS > float64(*e.policy.Preferences.PreferredMaxLatencyMS)) {
		row.preference = 1
	}
	if e.policy.Strategy == strategyThroughput && e.policy.Preferences.PreferredMinThroughput != nil && (perf == nil || perf.Throughput == nil || *perf.Throughput < float64(*e.policy.Preferences.PreferredMinThroughput)) {
		row.preference = 1
	}
	return row
}

func (e candidateEvaluator) qualify(row *rankedCandidate, provider Provider, exists bool, target Target, metadata ModelMetadata, demand *TokenDemand) string {
	reason := ""
	switch {
	case !exists:
		reason = "target_unknown"
	case !provider.Enabled:
		reason = "provider_not_active"
	case !(e.route.IsPassthrough() && e.operation == PassthroughOperation) && !provider.Supports(target.ProviderModel, e.operation, e.surface, e.mode):
		reason = "capability_not_certified"
	case row.shadow && (e.options.Mirror == nil || !sampled(target.ID, e.options.Mirror, target.Shadow.SampleRate)):
		reason = "shadow_not_sampled"
	}
	excluded := reason == "" && !row.shadow && !e.chosen.admits(target)
	if excluded && row.decision.Price == nil {
		return "selector_excluded"
	}
	if reason == "" {
		reason = capacityReason(metadata, demand)
	}
	if reason == "" {
		reason = row.checkConstraints(e.policy, e.options.Parameters)
	}
	for index, selector := range e.policy.Preferences.Order {
		if selectorMatches(selector, provider) {
			row.order = index
			break
		}
	}
	if reason == "" && e.policy.Preferences.AllowFallbacks != nil && !*e.policy.Preferences.AllowFallbacks && len(e.policy.Preferences.Order) > 0 && row.order == len(e.policy.Preferences.Order) {
		reason = "outside_preferred_order"
	}
	if reason == "" && e.options.CheckSlots {
		if provider.Network != nil && provider.Network.CredentialID != "" && e.options.CredentialEligibility != nil {
			if eligibility := e.options.CredentialEligibility(provider.Network.CredentialID); eligibility != Eligible {
				reason = "network_credential_" + string(eligibility)
			}
		}
	}
	if reason == "" && e.options.CheckSlots {
		row.slots, row.skipped = eligibleSlots(SelectSlots(provider, target.ProviderModel, e.route, e.options.KeyID, e.operation, e.surface, e.mode, e.affinity), e.options.CredentialEligibility)
		if len(row.slots) == 0 {
			reason = noSlotReason(row.skipped)
		}
	}
	if reason == "" && !excluded && !registry.PolicyFor(e.operation).BoundedWork {
		if refusal := e.options.WorkLimits.CheckUnbounded(&e.route, &provider, target.ProviderModel, row.slots, e.options.CallerCostExempt); refusal != nil {
			row.decision.Incompatibility = refusal
			return refusal.Code
		}
	}
	if reason == "" && !excluded && e.options.Prepare != nil && !e.lazyPrepare {
		reason = e.applyPrepared(row, provider, target, metadata)
	}
	row.attempt.Pricing = row.attempt.Pricing.ForOperation(e.operation)
	if priceReason := e.price(row, reason == ""); reason == "" {
		reason = priceReason
	}
	if excluded {
		row.allowed = reason == ""
		return "selector_excluded"
	}
	return reason
}

func CheckPrepared(policy EffectivePolicy, provider Provider, model string, price *rates.RoutingPrice, prepared *CandidatePreparation) string {
	if prepared == nil {
		return ""
	}
	metadata, _ := provider.lookupMetadata(model)
	if reason := capacityReason(metadata, prepared.Demand); reason != "" {
		return reason
	}
	return constraintReason(policy, provider, metadata, price, prepared.Parameters)
}

func prepareRankedCandidates(rows []rankedCandidate, policy EffectivePolicy, operation string, options Options) bool {
	eval := candidateEvaluator{operation: operation, policy: policy, options: options}
	foundPrimary := false
	anyFailed := false
	for i := range rows {
		row := &rows[i]
		if !row.decision.Eligible {
			continue
		}
		if !row.shadow && foundPrimary {
			continue
		}
		if reason := eval.applyPrepared(row, row.provider, row.target, row.metadata); reason != "" {
			row.decision.Eligible = false
			row.decision.Reason = &reason
			anyFailed = true
			continue
		}
		if !row.shadow {
			foundPrimary = true
		}
	}
	return anyFailed
}

func (e candidateEvaluator) applyPrepared(row *rankedCandidate, provider Provider, target Target, metadata ModelMetadata) string {
	prepared, err := e.options.Prepare(cloneProvider(provider), cloneTarget(target))
	if err != nil {
		reason := "unsupported_request_semantics"
		var detail incompatibilityError
		if errors.As(err, &detail) {
			code, field, requirement, message := detail.Incompatibility()
			row.decision.Incompatibility = &Incompatibility{Code: code, Field: field, Requirement: requirement, Message: message}
			reason = code
		}
		return reason
	}
	if prepared == nil {
		return ""
	}
	reason := capacityReason(metadata, prepared.Demand)
	if reason == "" {
		reason = row.checkConstraints(e.policy, prepared.Parameters)
	}
	row.recordDemand(prepared.Demand)
	if prepared.Pricing.Known() {
		row.attempt.Pricing = prepared.Pricing
	} else if prepared.Demand != nil {
		row.attempt.Pricing = prepared.Demand.exposure(e.operation)
	}
	return reason
}

func (row *rankedCandidate) recordDemand(demand *TokenDemand) {
	if demand == nil {
		return
	}
	row.decision.EstimatedInputTokens = new(demand.EstimatedInputTokens)
	row.decision.RequestedOutputTokens = ptr.Clone(demand.MaxOutputTokens)
	row.floorInput = demand.EstimatedInputTokens
	if demand.pricing.tokens {
		row.floorInput = demand.pricing.input
	}
}

func orderCandidates(rows []rankedCandidate, strategy, operation string) {
	var prices map[*rates.RoutingPrice]*big.Rat
	if strategy == strategyPrice {
		prices = make(map[*rates.RoutingPrice]*big.Rat)
	}
	scalar := func(price *rates.RoutingPrice) *big.Rat {
		if value, ok := prices[price]; ok {
			return value
		}
		value := price.Scalar(operation)
		prices[price] = value
		return value
	}
	slices.SortStableFunc(rows, func(a, b rankedCandidate) int {
		if a.decision.Eligible != b.decision.Eligible {
			if a.decision.Eligible {
				return -1
			}
			return 1
		}
		if a.decision.Unhealthy != b.decision.Unhealthy {
			if b.decision.Unhealthy {
				return -1
			}
			return 1
		}
		if order := cmp.Compare(a.attempt.Priority, b.attempt.Priority); order != 0 {
			return order
		}
		if order := cmp.Compare(a.locality, b.locality); order != 0 {
			return order
		}
		if order := cmp.Compare(a.order, b.order); order != 0 {
			return order
		}
		if order := cmp.Compare(a.preference, b.preference); order != 0 {
			return order
		}
		switch strategy {
		case strategyCapacity:
			ah, bh := a.decision.Headroom, b.decision.Headroom
			if order := compareKnown(ptr.Value(ah), ah != nil, ptr.Value(bh), bh != nil); order != 0 {
				return order
			}
		case strategyBoundedCost:
			if order := compareBoundedCost(a, b); order != 0 {
				return order
			}
		case strategyPrice:
			ap, bp := scalar(a.decision.Price), scalar(b.decision.Price)
			if (ap == nil) != (bp == nil) {
				if ap != nil {
					return -1
				}
				return 1
			}
			if ap != nil {
				if order := ap.Cmp(bp); order != 0 {
					return order
				}
			}
		case strategyLatency, strategyThroughput:
			ap, bp := a.decision.Performance, b.decision.Performance
			if strategy == strategyThroughput {
				if ap != nil && ap.Throughput == nil {
					ap = nil
				}
				if bp != nil && bp.Throughput == nil {
					bp = nil
				}
			}
			if (ap == nil) != (bp == nil) {
				if ap != nil {
					return -1
				}
				return 1
			}
			if ap != nil {
				if strategy == strategyLatency && ap.LatencyMS != bp.LatencyMS {
					return cmp.Compare(ap.LatencyMS, bp.LatencyMS)
				}
				if strategy == strategyThroughput && *ap.Throughput != *bp.Throughput {
					return cmp.Compare(*bp.Throughput, *ap.Throughput)
				}
			}
		}
		return cmp.Compare(b.attempt.Score, a.attempt.Score)
	})
}

// addCandidates retains every eligible target for execution. Preview ordinals
// account for credential slots; excluded credentials never spend the budget.
func (plan *Plan) addCandidates(rows []rankedCandidate, checkSlots bool) {
	ordinal := 0
	for _, row := range rows {
		if row.shadow {
			if row.decision.Eligible {
				plan.Shadows = append(plan.Shadows, row.attempt)
			}
			plan.Decisions = append(plan.Decisions, row.decision)
			continue
		}
		if !row.decision.Eligible {
			plan.Decisions = append(plan.Decisions, row.decision)
			continue
		}
		plan.Attempts = append(plan.Attempts, row.attempt)
		count := len(row.slots)
		if !checkSlots {
			count = 1
		}
		for i := 0; i < count; i++ {
			decision := row.decision
			if checkSlots {
				id := row.slots[i].ID
				decision.CredentialSlotID = &id
			}
			ordinal++
			if ordinal <= plan.Budget {
				n := ordinal
				decision.Attempt = &n
			} else {
				decision.Eligible = false
				reason := "attempt_budget_exhausted"
				decision.Reason = &reason
			}
			plan.Decisions = append(plan.Decisions, decision)
		}
		for _, slot := range row.skipped {
			decision := row.decision
			decision.Eligible = false
			decision.CredentialSlotID, decision.Reason = &slot.id, &slot.reason
			plan.Decisions = append(plan.Decisions, decision)
		}
	}
}

// skippedSlot is a credential slot planning skips because its credential
// version may not serve, with the plan reason that names why.
type skippedSlot struct {
	id, reason string
}

// eligibleSlots keeps a target's selected slots whose credential versions may
// serve and returns the rest as skipped, with their reasons. Skipped slots
// never spend the attempt budget.
func eligibleSlots(slots []Slot, eligibility func(string) Eligibility) ([]Slot, []skippedSlot) {
	if eligibility == nil {
		return slots, nil
	}
	var skipped []skippedSlot
	slots = slices.DeleteFunc(slots, func(slot Slot) bool {
		if slot.CredentialID == nil {
			return false
		}
		if e := eligibility(*slot.CredentialID); e != Eligible {
			skipped = append(skipped, skippedSlot{id: slot.ID, reason: "credential_" + string(e)})
			return true
		}
		return false
	})
	return slots, skipped
}

// noSlotReason names why a target has no credential slot to try: the reason
// every skipped slot shares, such as credential_lapsed, or
// no_eligible_credentials.
func noSlotReason(skipped []skippedSlot) string {
	if len(skipped) == 0 || slices.ContainsFunc(skipped, func(slot skippedSlot) bool { return slot.reason != skipped[0].reason }) {
		return "no_eligible_credentials"
	}
	return skipped[0].reason
}

func capacityReason(m ModelMetadata, demand *TokenDemand) string {
	if demand == nil {
		return ""
	}
	if m.ContextLength != nil {
		if demand.EstimatedInputTokens > *m.ContextLength {
			return "context_length_exceeded"
		}
		if demand.MaxOutputTokens != nil && saturatingSum(demand.EstimatedInputTokens, *demand.MaxOutputTokens) > *m.ContextLength {
			return "context_length_exceeded"
		}
	}
	if m.MaxOutputTokens != nil && demand.MaxOutputTokens != nil && *demand.MaxOutputTokens > *m.MaxOutputTokens {
		return "max_output_tokens_exceeded"
	}
	return ""
}

func saturatingSum(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func (row *rankedCandidate) checkConstraints(policy EffectivePolicy, parameters Names) string {
	reason, field := checkConstraints(policy, row.provider, row.metadata, row.decision.Price, parameters)
	if field != "" {
		row.decision.Incompatibility = &Incompatibility{
			Code: "unsupported_parameter", Field: field, Requirement: "require_parameters",
			Message: "Remove the parameter `" + field + "` or choose a model with confirmed support for it.",
		}
	}
	return reason
}

func unsupportedParameter(metadata ModelMetadata, names []string) string {
	var field string
	for _, name := range names {
		if metadata.SupportedParameters == nil || !slices.Contains(*metadata.SupportedParameters, name) {
			if field == "" || name < field {
				field = name
			}
		}
	}
	return field
}

func constraintReason(policy EffectivePolicy, p Provider, m ModelMetadata, price *rates.RoutingPrice, parameters Names) string {
	reason, _ := checkConstraints(policy, p, m, price, parameters)
	return reason
}

func checkConstraints(policy EffectivePolicy, p Provider, m ModelMetadata, price *rates.RoutingPrice, parameters Names) (string, string) {
	for i, c := range policy.Constraints {
		if c.Only != nil && !anySelector(c.Only, p) {
			return "provider_not_allowed", ""
		}
		if anySelector(c.Ignore, p) {
			return "provider_ignored", ""
		}
		if !factAllowed(c.Regions, m.Region) {
			return "region_not_allowed", ""
		}
		if !factAllowed(c.Quantizations, m.Quantization) {
			return "quantization_not_allowed", ""
		}
		if required(c.DenyDataCollection) && (m.DataCollection == nil || *m.DataCollection || m.Source == nil || m.ObservedAt == nil) {
			return "data_collection_not_allowed", ""
		}
		if required(c.RequireZeroDataRetention) && (m.ZeroDataRetention == nil || !*m.ZeroDataRetention || m.Source == nil || m.ObservedAt == nil) {
			return "zero_data_retention_required", ""
		}
		if required(c.RequireParameters) {
			if field := unsupportedParameter(m, parameters.list()); field != "" {
				if m.SupportedParameters == nil {
					return "parameters_unknown", field
				}
				return "parameter_not_supported", field
			}
		}
		if i < len(policy.ceilings) && policy.ceilings[i].active {
			ceiling := policy.ceilings[i]
			if ceiling.invalid || price == nil || !lessOrEqualRat(price.InputPerMillion, ceiling.input) || !lessOrEqualRat(price.OutputPerMillion, ceiling.output) || !lessOrEqualRat(price.UnitPrice, ceiling.unit) {
				return "price_ceiling_exceeded_or_unknown", ""
			}
		} else if len(c.MaxPrice) > 0 && string(c.MaxPrice) != "null" {
			var ceiling PriceCeiling
			if json.Unmarshal(c.MaxPrice, &ceiling) != nil || price == nil || !lessOrEqual(price.InputPerMillion, ceiling.Input) || !lessOrEqual(price.OutputPerMillion, ceiling.Output) || !lessOrEqual(price.UnitPrice, ceiling.Unit) {
				return "price_ceiling_exceeded_or_unknown", ""
			}
		}
	}
	return "", ""
}
