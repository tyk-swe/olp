package geminiinteractions

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/geminilifecycle"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/usage"
)

type modalityTokens struct {
	Modality string `json:"modality"`
	Tokens   int64  `json:"tokens"`
}

type snapshotInstaller interface {
	InstallSnapshots(context.Context, []limits.Snapshot) error
}

// Terminal observations belong to the original generation. The resource owner
// serializes competing GETs, cancellations and resumed streams across replicas.
func (s surface) observeInteraction(ctx context.Context, owner, localID, status string, object oif.Value) error {
	result, err := s.store.ObserveInteraction(ctx, owner, localID, status, terminalEvidence(status, object), s.kernel.Now())
	if err != nil {
		return err
	}
	if err := s.admission.InstallSnapshots(ctx, result.CostSnapshots); err != nil {
		s.kernel.Log.Warn("interaction cost snapshot application failed; reconciliation will repair it", "error_type", "cost_snapshot")
	}
	return nil
}

func terminalEvidence(status string, object oif.Value) usage.AttemptUsage {
	observed := interactionUsage(object)
	if observed == nil {
		return usage.AttemptUsage{Evidence: usage.EvidenceUnobservedUncertain}
	}
	return usage.ObservedAttemptUsage(observed, geminilifecycle.InteractionTurnFinished(status), "generation")
}

func (t turn) recordInteractionUsage(exchange *kernel.PinnedExchange, object oif.Value) {
	if t.x.ResourceCall() {
		return
	}
	observed := interactionUsage(object)
	if observed == nil {
		return
	}
	statusValue, _ := object.Lookup("status")
	status, _ := statusValue.Text()
	exchange.ObserveUsage(observed, geminilifecycle.InteractionTurnFinished(status))
	exchange.RecordEvidence()
}

func interactionUsage(object oif.Value) *wire.Usage {
	usageValue, ok := object.Lookup("usage")
	if !ok || usageValue.Kind() != oif.Object {
		return nil
	}
	var native struct {
		Input            *int64           `json:"total_input_tokens"`
		Output           *int64           `json:"total_output_tokens"`
		Cached           *int64           `json:"total_cached_tokens"`
		Thoughts         *int64           `json:"total_thought_tokens"`
		ToolUse          *int64           `json:"total_tool_use_tokens"`
		Total            *int64           `json:"total_tokens"`
		InputModalities  []modalityTokens `json:"input_tokens_by_modality"`
		CachedModalities []modalityTokens `json:"cached_tokens_by_modality"`
		OutputModalities []modalityTokens `json:"output_tokens_by_modality"`
	}
	if json.Unmarshal(usageValue.Bytes(), &native) != nil || native.Input == nil || native.Output == nil || *native.Input < 0 || *native.Output < 0 || native.Cached != nil && (*native.Cached < 0 || *native.Cached > *native.Input) {
		return nil
	}
	if slices.ContainsFunc(slices.Concat(native.InputModalities, native.CachedModalities, native.OutputModalities), func(count modalityTokens) bool { return count.Tokens < 0 }) {
		return nil
	}
	extended := geminilifecycle.ExtendedUsage(*native.Input, *native.Output, native.Cached, native.Thoughts, native.ToolUse, native.Total)
	if extended == nil {
		return nil
	}
	extended.AudioInputTokens, extended.ImageInputTokens = modalityShares(native.InputModalities)
	extended.CachedAudioInputTokens, extended.CachedImageInputTokens = modalityShares(native.CachedModalities)
	extended.AudioOutputTokens, extended.ImageOutputTokens = modalityShares(native.OutputModalities)
	return extended
}

func modalityShares(counts []modalityTokens) (audio, image *int64) {
	details := make([]geminilifecycle.LiveUsageDetail, len(counts))
	for i, count := range counts {
		details[i] = geminilifecycle.LiveUsageDetail{Modality: strings.ToUpper(count.Modality), TokenCount: count.Tokens}
	}
	audioTokens, imageTokens := geminilifecycle.UsageDetails(details)
	return positive(audioTokens), positive(imageTokens)
}

func positive(tokens int64) *int64 {
	if tokens <= 0 {
		return nil
	}
	return &tokens
}
