package routing

import (
	"encoding/json"
	"math"
	"slices"

	"github.com/tyk-swe/olp/internal/usage/rates"
)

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

func constraintReason(policy EffectivePolicy, p Provider, m ModelMetadata, price *rates.RoutingPrice, parameters Names) string {
	reason, _ := checkConstraints(policy, p, m, price, parameters)
	return reason
}

func checkConstraints(policy EffectivePolicy, p Provider, m ModelMetadata, price *rates.RoutingPrice, parameters Names) (string, string) {
	for i := range policy.Constraints {
		if reason, field := checkConstraint(policy, i, p, m, price, parameters); reason != "" {
			return reason, field
		}
	}
	return "", ""
}

func checkConstraint(policy EffectivePolicy, index int, p Provider, m ModelMetadata, price *rates.RoutingPrice, parameters Names) (string, string) {
	c := policy.Constraints[index]
	switch {
	case c.Only != nil && !anySelector(c.Only, p):
		return "provider_not_allowed", ""
	case anySelector(c.Ignore, p):
		return "provider_ignored", ""
	case !factAllowed(c.Regions, m.Region):
		return "region_not_allowed", ""
	case !factAllowed(c.Quantizations, m.Quantization):
		return "quantization_not_allowed", ""
	case required(c.DenyDataCollection) && (m.DataCollection == nil || *m.DataCollection || !metadataObserved(m)):
		return "data_collection_not_allowed", ""
	case required(c.RequireZeroDataRetention) && (m.ZeroDataRetention == nil || !*m.ZeroDataRetention || !metadataObserved(m)):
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
	if !withinPriceCeiling(policy, index, c.MaxPrice, price) {
		return "price_ceiling_exceeded_or_unknown", ""
	}
	return "", ""
}

func metadataObserved(m ModelMetadata) bool {
	return m.Source != nil && m.ObservedAt != nil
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

func withinPriceCeiling(policy EffectivePolicy, index int, raw json.RawMessage, price *rates.RoutingPrice) bool {
	if index < len(policy.ceilings) && policy.ceilings[index].active {
		ceiling := policy.ceilings[index]
		return !ceiling.invalid && price != nil &&
			lessOrEqualRat(price.InputPerMillion, ceiling.input) &&
			lessOrEqualRat(price.OutputPerMillion, ceiling.output) &&
			lessOrEqualRat(price.UnitPrice, ceiling.unit)
	}
	if len(raw) == 0 || string(raw) == "null" {
		return true
	}
	var ceiling PriceCeiling
	if json.Unmarshal(raw, &ceiling) != nil || price == nil {
		return false
	}
	return lessOrEqual(price.InputPerMillion, ceiling.Input) &&
		lessOrEqual(price.OutputPerMillion, ceiling.Output) &&
		lessOrEqual(price.UnitPrice, ceiling.Unit)
}
