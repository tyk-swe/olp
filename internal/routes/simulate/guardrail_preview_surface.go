package simulate

import (
	"slices"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/media"
	"github.com/tyk-swe/olp/internal/routing"
)

func guardrailPreviewCompatibility(route routing.Route, in guardrailPreviewSelection, window int) (guardrails.Compatibility, error) {
	if !slices.Contains(route.Operations, in.operation) {
		return guardrails.Compatibility{}, problem.Invalid("operation", "Choose an operation on the serving route.")
	}
	if in.retainsOutput && (in.operation != wire.OperationGeneration || in.surface != wire.Dialect(wire.Responses)) {
		return guardrails.Compatibility{}, problem.Invalid("retains_output", "Retained output is only available for OpenAI Responses.")
	}
	if family, ok := previewGenerationFamily(in.surface); in.operation == wire.OperationGeneration && ok {
		if family == wire.GeminiInteractions {
			return guardrails.Compatibility{Uninspected: true}, nil
		}
		uninspected := !interaction.HasGuardrailInputCoverage(family)
		if in.mode == "streaming" {
			return guardrails.Compatibility{
				StreamWindow: window, RetainsOutput: in.retainsOutput,
				Uninspected: uninspected, TypeSafeInput: route.ToolExecution == "gateway",
				StreamTextRewriteUnavailable: !family.CanRewriteGuardrailStreamText(),
			}, nil
		}
		return guardrails.Compatibility{
			RetainsOutput: in.retainsOutput, Uninspected: uninspected, TypeSafeInput: route.ToolExecution == "gateway",
		}, nil
	}
	if dialect, ok := registry.Lookup(in.surface); ok && dialect.Operation.ID == in.operation && in.mode == "unary" {
		if route.Fidelity.Strict() || registry.PolicyFor(in.operation).TransformedUnary {
			return guardrails.Compatibility{TypedUnary: true}, nil
		}
		if previewTransformedSurface(in.surface) {
			return guardrails.Compatibility{}, nil
		}
	}
	if previewBatchSurface(in) {
		return guardrails.Compatibility{}, nil
	}
	if previewUninspectedSurface(in) {
		return guardrails.Compatibility{Uninspected: true}, nil
	}
	return guardrails.Compatibility{}, problem.Invalid("surface", "Choose a supported surface for this operation, fidelity and mode.")
}

func previewBatchSurface(in guardrailPreviewSelection) bool {
	return in.mode == "unary" && in.operation == "batch" &&
		slices.Contains([]string{"openai-batch", "anthropic-batch", "gemini-batch", "cloud-batch"}, in.surface)
}

func previewGenerationFamily(surface string) (wire.Format, bool) {
	if family, native := protocols.NativeGenerationFamily(surface); native {
		return family, true
	}
	for _, family := range [...]wire.Format{wire.Chat, wire.Completions, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiInteractions, wire.Bedrock} {
		if wire.Dialect(family) == surface {
			return family, true
		}
	}
	return "", false
}

func previewTransformedSurface(surface string) bool {
	switch surface {
	case wire.Dialect(wire.Embeddings), wire.Dialect(wire.Moderation), wire.Dialect(wire.Rerank),
		wire.Dialect(wire.InputTokens), wire.Dialect(wire.AnthropicCount), wire.Dialect(wire.GeminiCount):
		return true
	}
	return false
}

func previewUninspectedSurface(in guardrailPreviewSelection) bool {
	if in.operation == "bedrock_invoke" && in.surface == "bedrock-invoke" {
		return true
	}
	if in.surface == "openai" && slices.Contains(vendors.MediaOperations(), in.operation) {
		return in.mode == "unary" || media.Operation(in.operation).SupportsStreaming()
	}
	if in.mode != "unary" {
		return false
	}
	return in.operation == "realtime" && slices.Contains([]string{"openai-realtime", "gemini-live", "native-duplex"}, in.surface) ||
		in.operation == "passthrough" && in.surface == "native"
}
