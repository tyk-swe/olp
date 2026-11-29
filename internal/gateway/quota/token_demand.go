package quota

import (
	"cmp"

	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/limits/admission"
)

type TokenDemand struct {
	Input  int64
	Output int64
	Total  int64
}

func DemandOf(e estimate.Estimate) TokenDemand {
	return TokenDemand{Input: e.InputExposure(), Output: e.Reply(), Total: e.Tokens()}
}

func CombinedDemand(tokens int64) TokenDemand {
	return TokenDemand{Input: tokens, Total: tokens}
}

func GenerationDemand(input, replyBound, candidates int64) TokenDemand {
	output := multiplyBounded(cmp.Or(replyBound, estimate.DefaultOutputTokens), max(candidates, 1))
	return TokenDemand{Input: input, Output: output, Total: AddBounded(input, output)}
}

func SettledAttemptUsage(fact *events.AttemptFact, demand TokenDemand) *admission.TokenUsage {
	if fact == nil {
		return nil
	}
	total := TotalTokens(fact.Usage)
	if total == nil {
		return nil
	}
	usage := fact.Usage
	input := min(usage.InputTokens, maxEstimate)
	if cached := usage.CachedInputTokens; cached != nil && *cached >= 0 && *cached <= input {
		input -= *cached
	}
	settled := &admission.TokenUsage{
		Input:  input,
		Output: min(usage.OutputTokens, maxEstimate),
		Total:  *total,
		Credit: !fact.BillingUncertain,
	}
	if fact.BillingUncertain {
		settled.Total = max(settled.Total, demand.Total)
	}
	return settled
}

func AddOptional(current, delta *int64) *int64 {
	if delta == nil {
		return current
	}
	if current == nil {
		return new(*delta)
	}
	return new(AddBounded(*current, *delta))
}

func MergeUsage(base, delta wire.Usage) wire.Usage {
	return wire.Usage{
		InputTokens:             AddBounded(base.InputTokens, delta.InputTokens),
		OutputTokens:            AddBounded(base.OutputTokens, delta.OutputTokens),
		TotalTokens:             AddBounded(base.TotalTokens, delta.TotalTokens),
		CachedInputTokens:       AddOptional(base.CachedInputTokens, delta.CachedInputTokens),
		CacheWriteInputTokens:   AddOptional(base.CacheWriteInputTokens, delta.CacheWriteInputTokens),
		CacheWrite5MInputTokens: AddOptional(base.CacheWrite5MInputTokens, delta.CacheWrite5MInputTokens),
		CacheWrite1HInputTokens: AddOptional(base.CacheWrite1HInputTokens, delta.CacheWrite1HInputTokens),
		AudioInputTokens:        AddOptional(base.AudioInputTokens, delta.AudioInputTokens),
		CachedAudioInputTokens:  AddOptional(base.CachedAudioInputTokens, delta.CachedAudioInputTokens),
		AudioOutputTokens:       AddOptional(base.AudioOutputTokens, delta.AudioOutputTokens),
		ImageInputTokens:        AddOptional(base.ImageInputTokens, delta.ImageInputTokens),
		CachedImageInputTokens:  AddOptional(base.CachedImageInputTokens, delta.CachedImageInputTokens),
		ImageOutputTokens:       AddOptional(base.ImageOutputTokens, delta.ImageOutputTokens),
		ReasoningTokens:         AddOptional(base.ReasoningTokens, delta.ReasoningTokens),
		ToolCalls:               base.ToolCalls,
		MediaUnits:              base.MediaUnits,
	}
}
