package usage

import (
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/retained"
)

// ObservedAttemptUsage converts provider counters to the accounting dimensions
// shared by live requests and deferred results.
func ObservedAttemptUsage(u *wire.Usage, complete bool, operation string) AttemptUsage {
	if u == nil {
		return AttemptUsage{Evidence: EvidenceUnobservedUncertain}
	}
	evidence := AttemptUsage{Evidence: EvidenceFrom(true, complete, !complete)}
	// Retained control and search calls consume no tokens: an empty
	// counter set is tokenless evidence, not explicit zero token
	// dimensions, so a per-request-only price can still apply.
	tokenless := u.MediaUnits == nil && u.InputTokens == 0 && u.OutputTokens == 0 && u.CachedInputTokens == nil &&
		retained.Operation(operation)
	if !tokenless && (u.MediaUnits == nil || u.InputTokens != 0 || u.OutputTokens != 0 || u.CachedInputTokens != nil) {
		input, output := max(u.InputTokens, 0), max(u.OutputTokens, 0)
		evidence.InputTokens, evidence.OutputTokens = &input, &output
	}
	if u.CachedInputTokens != nil {
		cached := max(*u.CachedInputTokens, 0)
		evidence.CachedInputTokens = &cached
	}
	evidence.CacheWriteInputTokens = u.CacheWriteInputTokens
	evidence.CacheWrite5MInputTokens = u.CacheWrite5MInputTokens
	evidence.CacheWrite1HInputTokens = u.CacheWrite1HInputTokens
	evidence.MediaUnits = u.MediaUnits
	evidence.AudioInputTokens = u.AudioInputTokens
	evidence.CachedAudioInputTokens = u.CachedAudioInputTokens
	evidence.AudioOutputTokens = u.AudioOutputTokens
	evidence.ImageInputTokens = u.ImageInputTokens
	evidence.CachedImageInputTokens = u.CachedImageInputTokens
	evidence.ImageOutputTokens = u.ImageOutputTokens
	evidence.ToolCalls = u.ToolCalls
	if operation == "embeddings" {
		evidence.OutputTokens = nil
	}
	if !ConsistentUsage(&evidence) {
		evidence.CachedAudioInputTokens = nil
		evidence.AudioInputTokens = nil
		evidence.AudioOutputTokens = nil
		evidence.CachedImageInputTokens = nil
		evidence.ImageInputTokens = nil
		evidence.ImageOutputTokens = nil
		evidence.ToolCalls = nil
		if validateUsageDimensions(evidence.UsageQuantities) != nil {
			evidence.CachedInputTokens = nil
			evidence.CacheWriteInputTokens = nil
			evidence.CacheWrite5MInputTokens = nil
			evidence.CacheWrite1HInputTokens = nil
		}
		evidence.Evidence = EvidenceFrom(true, false, !complete)
	}
	return evidence
}
