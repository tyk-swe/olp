package routing

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type candidateEvaluator struct {
	source      selectionSource
	route       Route
	routeID     uuid.UUID
	modelSuffix string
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
	routeID, err := eval.route.routingUUID.resolve(eval.route.RoutingID)
	if err != nil {
		return nil, &SelectionError{Code: NoEligibleTargets}
	}
	now := eval.now
	if now.IsZero() {
		now = time.Now()
	}
	bound := eval
	bound.routeID = routeID
	bound.now = now
	rows := make([]rankedCandidate, 0, len(bound.route.Targets))
	for _, target := range bound.route.Targets {
		rows = append(rows, bound.evaluate(target))
	}
	return rows, nil
}

func resolveTargetModel(pattern, suffix string) (string, bool) {
	if !strings.Contains(pattern, "*") {
		return pattern, pattern != ""
	}
	if suffix == "" || !ids.ValidModelSuffix(suffix) {
		return "", false
	}
	resolved := strings.Replace(pattern, "*", suffix, 1)
	if strings.Contains(resolved, "*") || !ids.ValidModelSuffix(resolved) {
		return "", false
	}
	return resolved, true
}

func (e candidateEvaluator) evaluate(target Target) rankedCandidate {
	resolvedModel, modelOK := resolveTargetModel(target.ProviderModel, e.modelSuffix)
	if modelOK {
		target.ProviderModel = resolvedModel
	}
	provider, exists := e.source.lookupProvider(target.ProviderID)
	metadata, _ := provider.lookupMetadata(target.ProviderModel)
	demand := e.targetDemand(target, metadata)
	price := e.options.Inputs.Price(string(provider.Kind), provider.ID, provider.VendorID, target.ProviderModel, e.operation, e.now)
	discount := e.options.Inputs.Discount(string(provider.Kind), provider.ID, provider.VendorID, e.now)
	perf := e.options.Inputs.Metrics(provider.ID, target.ProviderModel, e.operation, e.mode, e.now)
	targetID, targetErr := target.routingUUID.resolve(target.RoutingID)

	row := rankedCandidate{
		provider:   provider,
		target:     target,
		metadata:   metadata,
		floorInput: floorInputTokens(demand),
		attempt:    e.initialAttempt(target, targetID, provider, demand, price, discount, perf),
		decision:   e.initialDecision(target, provider, metadata, demand, price, perf),
		order:      len(e.policy.Preferences.Order),
		preference: e.preferencePenalty(perf),
		locality:   e.localityPenalty(provider, metadata),
		shadow:     target.Shadow != nil,
	}
	reason := e.qualify(&row, exists && modelOK, demand)
	if targetErr != nil || !modelOK {
		reason = "target_unknown"
	}
	if reason != "" {
		row.decision.Reason = &reason
	} else {
		row.decision.Eligible = true
	}
	return row
}

func (e candidateEvaluator) targetDemand(target Target, metadata ModelMetadata) *TokenDemand {
	if e.options.Demand != nil && (!e.options.Live || e.options.EstimateCost || metadata.ContextLength != nil || metadata.MaxOutputTokens != nil) {
		return e.options.Demand(cloneTarget(target))
	}
	return e.options.TokenDemand
}

func (e candidateEvaluator) initialDecision(target Target, provider Provider, metadata ModelMetadata, demand *TokenDemand, price *rates.RoutingPrice, perf *signals.Performance) Decision {
	shadow := target.Shadow != nil
	var selector, vendor *string
	if e.chosen.selector != nil && !shadow {
		selector = new(e.chosen.selector.ID)
	}
	if provider.VendorID != "" {
		vendor = new(provider.VendorID)
	}
	var estimatedInput, requestedOutput *int64
	if demand != nil {
		estimatedInput = new(demand.EstimatedInputTokens)
		requestedOutput = ptr.Clone(demand.MaxOutputTokens)
	}
	return Decision{
		TargetID:              target.ID,
		ProviderID:            target.ProviderID,
		UpstreamModel:         target.ProviderModel,
		Priority:              target.Priority,
		Strategy:              e.policy.Strategy,
		Shadow:                shadow,
		Selector:              selector,
		Unhealthy:             e.options.Unhealthy != nil && e.options.Unhealthy(target.ProviderID),
		VendorID:              vendor,
		MetadataObservedAt:    ptr.Clone(metadata.ObservedAt),
		ContextLength:         ptr.Clone(metadata.ContextLength),
		MaxOutputTokens:       ptr.Clone(metadata.MaxOutputTokens),
		EstimatedInputTokens:  estimatedInput,
		RequestedOutputTokens: requestedOutput,
		Price:                 price,
		MaxCost:               ptr.Clone(e.policy.MaxCost),
		Performance:           perf,
	}
}

func (e candidateEvaluator) initialAttempt(target Target, targetID uuid.UUID, provider Provider, demand *TokenDemand, price *rates.RoutingPrice, discount *rates.RoutingDiscount, perf *signals.Performance) Attempt {
	pricing := e.options.Pricing
	if !pricing.Known() && !e.lazyPrepare {
		pricing = demand.exposure(e.operation)
	}
	return Attempt{
		TargetID:           target.ID,
		ProviderID:         target.ProviderID,
		ProviderRevisionID: provider.RevisionID,
		ProviderKind:       string(provider.Kind),
		UpstreamModel:      target.ProviderModel,
		VendorID:           provider.VendorID,
		Timeout:            time.Duration(target.Timeout) * time.Millisecond,
		Priority:           target.Priority,
		Score:              Score(e.routeID, targetID, target.Weight, e.operation, e.surface, e.mode, e.affinity),
		Strategy:           e.policy.Strategy,
		PolicyDigest:       e.policy.Digest,
		Performance:        perf,
		Price:              price,
		Discount:           discount,
		Pricing:            pricing,
	}
}

func (e candidateEvaluator) localityPenalty(provider Provider, metadata ModelMetadata) int {
	if e.options.Region == "" {
		return 0
	}
	region := provider.CloudRegion
	if region == "" && metadata.Region != nil {
		region = *metadata.Region
	}
	if region != e.options.Region {
		return 1
	}
	return 0
}

func (e candidateEvaluator) preferencePenalty(perf *signals.Performance) int {
	switch e.policy.Strategy {
	case strategyLatency:
		if e.policy.Preferences.PreferredMaxLatencyMS != nil && (perf == nil || perf.LatencyMS > float64(*e.policy.Preferences.PreferredMaxLatencyMS)) {
			return 1
		}
	case strategyThroughput:
		if e.policy.Preferences.PreferredMinThroughput != nil && (perf == nil || perf.Throughput == nil || *perf.Throughput < float64(*e.policy.Preferences.PreferredMinThroughput)) {
			return 1
		}
	}
	return 0
}

func (e candidateEvaluator) qualify(row *rankedCandidate, exists bool, demand *TokenDemand) string {
	if reason := e.staticDisqualification(row, exists); reason != "" {
		row.order = preferredOrder(e.policy.Preferences.Order, row.provider)
		return e.finalizePrice(row, reason)
	}
	excluded := !row.shadow && !e.chosen.admits(row.target)
	if excluded && row.decision.Price == nil {
		return "selector_excluded"
	}
	row.order = preferredOrder(e.policy.Preferences.Order, row.provider)
	if reason := e.checkPolicyAndSlots(row, demand); reason != "" {
		e.finalizePrice(row, reason)
		if excluded {
			return "selector_excluded"
		}
		return reason
	}
	if !excluded {
		if !registry.PolicyFor(e.operation).BoundedWork {
			if refusal := e.options.WorkLimits.CheckUnbounded(&e.route, &row.provider, row.target.ProviderModel, row.slots, e.options.CallerCostExempt); refusal != nil {
				row.decision.Incompatibility = refusal
				return refusal.Code
			}
		}
		if e.options.Prepare != nil && !e.lazyPrepare {
			if reason := e.applyPrepared(row); reason != "" {
				return e.finalizePrice(row, reason)
			}
		}
	}
	reason := e.finalizePrice(row, "")
	if excluded {
		row.allowed = reason == ""
		return "selector_excluded"
	}
	return reason
}

func (e candidateEvaluator) allowsUncataloged(provider Provider, model string) bool {
	if !e.route.AllowsUncatalogedModels() || e.route.Fidelity.Strict() {
		return false
	}
	if provider.Cataloged(model) {
		return false
	}
	if !slices.Contains(e.route.Operations, e.operation) {
		return false
	}
	return provider.Connector().Supports(e.operation, e.surface, e.mode)
}

func (e candidateEvaluator) staticDisqualification(row *rankedCandidate, exists bool) string {
	switch {
	case !exists:
		return "target_unknown"
	case !row.provider.Enabled:
		return "provider_not_active"
	case !(e.route.IsPassthrough() && e.operation == PassthroughOperation) &&
		!row.provider.Supports(row.target.ProviderModel, e.operation, e.surface, e.mode) &&
		!e.allowsUncataloged(row.provider, row.target.ProviderModel):
		return "capability_not_certified"
	case row.shadow && (e.options.Mirror == nil || !sampled(row.target.ID, e.options.Mirror, row.target.Shadow.SampleRate)):
		return "shadow_not_sampled"
	default:
		return ""
	}
}

func (e candidateEvaluator) checkPolicyAndSlots(row *rankedCandidate, demand *TokenDemand) string {
	if reason := capacityReason(row.metadata, demand); reason != "" {
		return reason
	}
	if reason := row.checkConstraints(e.policy, e.options.Parameters); reason != "" {
		return reason
	}
	if e.outsidePreferredOrder(row.order) {
		return "outside_preferred_order"
	}
	if !e.options.CheckSlots {
		return ""
	}
	if reason := e.networkCredentialReason(row.provider); reason != "" {
		return reason
	}
	row.slots, row.skipped = eligibleSlots(
		SelectSlots(row.provider, row.target.ProviderModel, e.route, e.options.KeyID, e.operation, e.surface, e.mode, e.affinity),
		e.options.CredentialEligibility,
	)
	if len(row.slots) == 0 {
		return noSlotReason(row.skipped)
	}
	return ""
}

func (e candidateEvaluator) outsidePreferredOrder(order int) bool {
	return e.policy.Preferences.AllowFallbacks != nil && !*e.policy.Preferences.AllowFallbacks &&
		len(e.policy.Preferences.Order) > 0 && order == len(e.policy.Preferences.Order)
}

func (e candidateEvaluator) networkCredentialReason(provider Provider) string {
	if provider.Network == nil || provider.Network.CredentialID == "" || e.options.CredentialEligibility == nil {
		return ""
	}
	if eligibility := e.options.CredentialEligibility(provider.Network.CredentialID); eligibility != Eligible {
		return "network_credential_" + string(eligibility)
	}
	return ""
}

func (e candidateEvaluator) finalizePrice(row *rankedCandidate, reason string) string {
	row.attempt.Pricing = row.attempt.Pricing.ForOperation(e.operation)
	if priceReason := e.price(row, reason == ""); reason == "" {
		return priceReason
	}
	return reason
}

func preferredOrder(order []string, provider Provider) int {
	for index, selector := range order {
		if selectorMatches(selector, provider) {
			return index
		}
	}
	return len(order)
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
		if reason := eval.applyPrepared(row); reason != "" {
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

func (e candidateEvaluator) applyPrepared(row *rankedCandidate) string {
	prepared, err := e.options.Prepare(cloneServingProvider(row.provider), cloneTarget(row.target))
	if err != nil {
		var detail incompatibilityError
		if errors.As(err, &detail) {
			code, field, requirement, message := detail.Incompatibility()
			row.decision.Incompatibility = &Incompatibility{Code: code, Field: field, Requirement: requirement, Message: message}
			return code
		}
		return "unsupported_request_semantics"
	}
	if prepared == nil {
		return ""
	}
	reason := capacityReason(row.metadata, prepared.Demand)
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

func floorInputTokens(demand *TokenDemand) int64 {
	if demand == nil {
		return 0
	}
	if demand.pricing.tokens {
		return demand.pricing.input
	}
	return demand.EstimatedInputTokens
}

func (row *rankedCandidate) recordDemand(demand *TokenDemand) {
	if demand == nil {
		return
	}
	row.decision.EstimatedInputTokens = new(demand.EstimatedInputTokens)
	row.decision.RequestedOutputTokens = ptr.Clone(demand.MaxOutputTokens)
	row.floorInput = floorInputTokens(demand)
}

type skippedSlot struct {
	id, reason string
}

func eligibleSlots(slots []Slot, eligibility func(string) Eligibility) ([]Slot, []skippedSlot) {
	if eligibility == nil {
		return slots, nil
	}
	kept := make([]Slot, 0, len(slots))
	var skipped []skippedSlot
	for _, slot := range slots {
		if slot.CredentialID == nil {
			kept = append(kept, slot)
			continue
		}
		if status := eligibility(*slot.CredentialID); status != Eligible {
			skipped = append(skipped, skippedSlot{id: slot.ID, reason: "credential_" + string(status)})
			continue
		}
		kept = append(kept, slot)
	}
	return kept, skipped
}

func noSlotReason(skipped []skippedSlot) string {
	if len(skipped) == 0 || slices.ContainsFunc(skipped, func(slot skippedSlot) bool { return slot.reason != skipped[0].reason }) {
		return "no_eligible_credentials"
	}
	return skipped[0].reason
}
