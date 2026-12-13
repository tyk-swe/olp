package interaction

import (
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func inputFields(encodedWire wire.Format) []string {
	common := "model stream tools tool_choice temperature top_p top_k max_tokens metadata"
	switch encodedWire {
	case wire.Completions:
		return strings.Fields("model prompt stream stream_options temperature top_p max_tokens stop n best_of echo logprobs presence_penalty frequency_penalty logit_bias seed user suffix")
	case wire.Chat:
		return strings.Fields(common + " messages max_completion_tokens stream_options stop n presence_penalty frequency_penalty logit_bias seed response_format parallel_tool_calls logprobs top_logprobs user service_tier store reasoning_effort prompt_cache_key prompt_cache_retention safety_identifier verbosity prediction modalities audio web_search_options extra_body")
	case wire.Responses:
		return strings.Fields(common + " input instructions max_output_tokens text parallel_tool_calls truncation service_tier store previous_response_id conversation background reasoning include prompt_cache_key prompt_cache_retention safety_identifier prompt max_tool_calls top_logprobs stream_options user")
	case wire.Anthropic:
		return strings.Fields(common + " messages system stop_sequences anthropic_version thinking output_config service_tier betas context_management container cache_control")
	case wire.Gemini:
		return strings.Fields("contents systemInstruction system_instruction generationConfig generation_config tools toolConfig tool_config safetySettings safety_settings cachedContent cached_content labels")
	case wire.Bedrock:
		return strings.Fields("messages system inferenceConfig toolConfig guardrailConfig additionalModelRequestFields additionalModelResponseFieldPaths requestMetadata performanceConfig promptVariables outputConfig cachePoint")
	}
	return nil
}

func checkInputCoverage(encodedWire wire.Format, document oif.Document) error {
	if len(inputFields(encodedWire)) == 0 {
		return incompatible("policy_conflict", "", "input_policy_coverage", "The input policy has no inspection contract for this wire format.")
	}
	for _, name := range []string{"messages", "contents", "input", "prompt", "system", "systemInstruction", "system_instruction"} {
		if value, present := document.Root().Lookup(name); present {
			if err := inspectableContent(value); err != nil {
				return err
			}
		}
	}
	return nil
}

func inspectableContent(value oif.Value) error {
	switch value.Kind() {
	case oif.Absent, oif.Null, oif.String, oif.Object, oif.Array:
		return nil
	default:
		return incompatible("policy_conflict", "/messages", "input_policy_coverage", "The input policy requires inspectable native content.")
	}
}

// CheckGuardrailCoverage applies the native inspection contract to platform guardrails.
func CheckGuardrailCoverage(format wire.Format, document oif.Document) error {
	return checkInputCoverage(format, document)
}

func HasGuardrailInputCoverage(format wire.Format) bool {
	return len(inputFields(format)) != 0
}
