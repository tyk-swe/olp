package protocols

import (
	"encoding/base64"
	"github.com/aws/smithy-go/eventstream"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"math"
)

// BedrockUsageObservation preserves count presence. Zero is an observation;
// omission does not prove that a generation consumed no tokens.
type BedrockUsageObservation struct {
	Value                                     *wire.Usage
	InputPresent, OutputPresent, TotalPresent bool
	Authoritative                             bool
}

type bedrockUsageNames struct{ input, output, read, write, total string }

var (
	converseUsageNames   = bedrockUsageNames{"inputTokens", "outputTokens", "cacheReadInputTokens", "cacheWriteInputTokens", "totalTokens"}
	invocationUsageNames = bedrockUsageNames{"inputTokenCount", "outputTokenCount", "cacheReadInputTokenCount", "cacheWriteInputTokenCount", ""}
	anthropicUsageNames  = bedrockUsageNames{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", ""}
)

func observedBedrockCount(value oif.Value, name string, nullable bool) (int64, bool, error) {
	if name == "" {
		return 0, false, nil
	}
	field, present := value.Lookup(name)
	if !present || nullable && field.Kind() == oif.Null {
		return 0, false, nil
	}
	count, ok := wire.Count(field)
	if !ok {
		return 0, false, protocolError("invalid Bedrock usage count")
	}
	return count, true, nil
}

func observedBedrockUsage(value oif.Value, names bedrockUsageNames, anthropic, strictTotal bool) (BedrockUsageObservation, error) {
	var result BedrockUsageObservation
	if value.Kind() == oif.Absent || value.Kind() == oif.Null {
		return result, nil
	}
	if value.Kind() != oif.Object {
		return result, protocolError("invalid Bedrock usage")
	}
	input, hasInput, err := observedBedrockCount(value, names.input, false)
	if err != nil {
		return result, err
	}
	output, hasOutput, err := observedBedrockCount(value, names.output, false)
	if err != nil {
		return result, err
	}
	read, hasRead, err := observedBedrockCount(value, names.read, true)
	if err != nil {
		return result, err
	}
	write, hasWrite, err := observedBedrockCount(value, names.write, true)
	if err != nil {
		return result, err
	}
	var total int64
	var hasTotal bool
	if strictTotal {
		total, hasTotal, err = observedBedrockCount(value, names.total, true)
		if err != nil {
			return result, err
		}
	} else if names.total != "" {
		total, hasTotal = wire.Count(wire.Field(value, names.total))
	}
	u := &wire.Usage{OutputTokens: output}
	if hasRead {
		u.CachedInputTokens = &read
	}
	if hasWrite {
		u.CacheWriteInputTokens = &write
	}
	if err := observedBedrockCacheDetails(value, u, anthropic); err != nil {
		return result, err
	}
	if read > math.MaxInt64-input || write > math.MaxInt64-input-read || output > math.MaxInt64-input-read-write {
		return result, protocolError("usage count overflow")
	}
	u.InputTokens = input + read + write
	u.TotalTokens = u.InputTokens + output
	if hasTotal {
		u.TotalTokens = total
	}
	if !hasInput && !hasOutput && !hasRead && !hasWrite && !hasTotal {
		return result, nil
	}
	result.Value, result.InputPresent, result.OutputPresent, result.TotalPresent = u, hasInput, hasOutput, hasTotal
	return result, nil
}

func observedBedrockCacheDetails(value oif.Value, usage *wire.Usage, anthropic bool) error {
	if anthropic {
		creation, present := value.Lookup("cache_creation")
		if present && creation.Kind() != oif.Null {
			if creation.Kind() != oif.Object {
				return protocolError("invalid Bedrock cache creation detail")
			}
			short, hasShort, err := observedBedrockCount(creation, "ephemeral_5m_input_tokens", true)
			if err != nil {
				return err
			}
			long, hasLong, err := observedBedrockCount(creation, "ephemeral_1h_input_tokens", true)
			if err != nil {
				return err
			}
			if hasShort {
				usage.CacheWrite5MInputTokens = &short
			}
			if hasLong {
				usage.CacheWrite1HInputTokens = &long
			}
		}
	} else {
		details, present := value.Lookup("cacheDetails")
		if present && details.Kind() != oif.Null {
			if details.Kind() != oif.Array {
				return protocolError("invalid Bedrock cache details")
			}
			for _, detail := range details.Elements() {
				if detail.Kind() != oif.Object {
					return protocolError("invalid Bedrock cache detail")
				}
				ttlValue, _ := detail.Lookup("ttl")
				ttl, _ := ttlValue.Chars()
				count, present, err := observedBedrockCount(detail, "inputTokens", false)
				if err != nil || !present {
					return protocolError("invalid Bedrock cache detail count")
				}
				switch ttl {
				case "5m":
					if usage.CacheWrite5MInputTokens != nil {
						return protocolError("duplicate Bedrock cache TTL")
					}
					usage.CacheWrite5MInputTokens = &count
				case "1h":
					if usage.CacheWrite1HInputTokens != nil {
						return protocolError("duplicate Bedrock cache TTL")
					}
					usage.CacheWrite1HInputTokens = &count
				}
			}
		}
	}
	short, long := bedrockOptionalCount(usage.CacheWrite5MInputTokens), bedrockOptionalCount(usage.CacheWrite1HInputTokens)
	if short > math.MaxInt64-long || short+long > bedrockOptionalCount(usage.CacheWriteInputTokens) {
		return protocolError("Bedrock cache write detail exceeds total")
	}
	if usage.CacheWriteInputTokens == nil && (usage.CacheWrite5MInputTokens != nil || usage.CacheWrite1HInputTokens != nil) {
		return protocolError("Bedrock cache write detail without total")
	}
	return nil
}

func bedrockOptionalCount(count *int64) int64 {
	if count == nil {
		return 0
	}
	return *count
}

// Merge keeps unnamed categories and adopts explicit zero counts. Authoritative
// metrics replace earlier partials. Native totalTokens is retained verbatim;
// canonical input includes cache categories that Bedrock reports separately.
func (observed BedrockUsageObservation) Merge(previous *wire.Usage) (*wire.Usage, error) {
	if observed.Value == nil {
		return previous, nil
	}
	if previous == nil {
		return observed.Value, nil
	}
	if observed.Authoritative {
		if previous.CachedInputTokens == nil && previous.CacheWriteInputTokens == nil &&
			previous.CacheWrite5MInputTokens == nil && previous.CacheWrite1HInputTokens == nil {
			return observed.Value, nil
		}
		merged := *observed.Value
		// Summary counts replace the aggregate, while unnamed cache categories
		// retain already observed billing evidence from the native message.
		if merged.CachedInputTokens == nil {
			merged.CachedInputTokens = previous.CachedInputTokens
		}
		if merged.CacheWriteInputTokens == nil {
			merged.CacheWriteInputTokens = previous.CacheWriteInputTokens
		}
		if merged.CacheWriteInputTokens != nil && previous.CacheWriteInputTokens != nil &&
			*merged.CacheWriteInputTokens == *previous.CacheWriteInputTokens {
			if merged.CacheWrite5MInputTokens == nil {
				merged.CacheWrite5MInputTokens = previous.CacheWrite5MInputTokens
			}
			if merged.CacheWrite1HInputTokens == nil {
				merged.CacheWrite1HInputTokens = previous.CacheWrite1HInputTokens
			}
		}
		read, write := bedrockOptionalCount(merged.CachedInputTokens), bedrockOptionalCount(merged.CacheWriteInputTokens)
		if read > merged.InputTokens || write > merged.InputTokens-read {
			return nil, protocolError("Bedrock cache categories exceed input total")
		}
		short, long := bedrockOptionalCount(merged.CacheWrite5MInputTokens), bedrockOptionalCount(merged.CacheWrite1HInputTokens)
		if short > math.MaxInt64-long || short+long > write {
			return nil, protocolError("Bedrock cache write detail exceeds total")
		}
		return &merged, nil
	}
	merged := *previous
	input := merged.InputTokens - bedrockOptionalCount(merged.CachedInputTokens) - bedrockOptionalCount(merged.CacheWriteInputTokens)
	if observed.InputPresent {
		input = observed.Value.InputTokens - bedrockOptionalCount(observed.Value.CachedInputTokens) - bedrockOptionalCount(observed.Value.CacheWriteInputTokens)
	}
	if observed.OutputPresent {
		merged.OutputTokens = observed.Value.OutputTokens
	}
	if observed.Value.CachedInputTokens != nil {
		merged.CachedInputTokens = observed.Value.CachedInputTokens
	}
	if observed.Value.CacheWriteInputTokens != nil {
		merged.CacheWriteInputTokens = observed.Value.CacheWriteInputTokens
	}
	if observed.Value.CacheWrite5MInputTokens != nil {
		merged.CacheWrite5MInputTokens = observed.Value.CacheWrite5MInputTokens
	}
	if observed.Value.CacheWrite1HInputTokens != nil {
		merged.CacheWrite1HInputTokens = observed.Value.CacheWrite1HInputTokens
	}
	read, write := bedrockOptionalCount(merged.CachedInputTokens), bedrockOptionalCount(merged.CacheWriteInputTokens)
	if input < 0 || read > math.MaxInt64-input || write > math.MaxInt64-input-read || merged.OutputTokens > math.MaxInt64-input-read-write {
		return nil, protocolError("usage count overflow")
	}
	merged.InputTokens = input + read + write
	merged.TotalTokens = merged.InputTokens + merged.OutputTokens
	if observed.TotalPresent {
		merged.TotalTokens = observed.Value.TotalTokens
	}
	short, long := bedrockOptionalCount(merged.CacheWrite5MInputTokens), bedrockOptionalCount(merged.CacheWrite1HInputTokens)
	if short > math.MaxInt64-long || short+long > write {
		return nil, protocolError("Bedrock cache write detail exceeds total")
	}
	return &merged, nil
}

// BedrockObservation describes native completion evidence without rewriting
// the EventStream message. Usage is projected from this one bounded source; delivery remains caller-owned.
type BedrockObservation struct {
	Source   oif.Document
	Native   oif.Document
	Kind     string
	Terminal bool
	Failed   bool
	Usage    BedrockUsageObservation
}

func ObserveBedrockEvent(message *eventstream.Message, limit int) (BedrockObservation, error) {
	observation := BedrockObservation{Kind: awsframe.Header(*message, ":event-type")}
	if awsframe.Header(*message, ":message-type") != "event" {
		observation.Failed = true
		if len(message.Payload) == 0 {
			return observation, nil
		}
		source, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true})
		if err != nil || source.Root().Kind() != oif.Object {
			return observation, protocolError("invalid native Bedrock event")
		}
		observation.Source = source
		return observation, nil
	}
	source, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true})
	if err != nil || source.Root().Kind() != oif.Object {
		return observation, protocolError("invalid native Bedrock event")
	}
	observation.Source = source
	switch observation.Kind {
	case "messageStop":
		reason, ok := source.Root().Lookup("stopReason")
		text, valid := reason.Chars()
		if !ok || !valid || text == "" {
			return observation, protocolError("invalid Converse terminal event")
		}
		observation.Terminal = true
	case "chunk":
		encoded, ok := source.Root().Lookup("bytes")
		if !ok || encoded.Kind() != oif.String {
			return observation, protocolError("invalid native Bedrock chunk")
		}
		text, _ := encoded.Chars()
		decoded, err := base64.StdEncoding.DecodeString(text)
		if err != nil {
			return observation, protocolError("invalid native Bedrock chunk encoding")
		}
		native, err := oif.ParseJSON(decoded, oif.Limits{MaxBytes: limit, AllowDuplicateKeys: true})
		if err != nil || native.Root().Kind() != oif.Object {
			return observation, protocolError("invalid native Bedrock chunk document")
		}
		observation.Native = native
		kind, _ := native.Root().Lookup("type")
		observation.Kind, _ = kind.Chars()
		observation.Terminal = observation.Kind == "message_stop"
		observation.Failed = observation.Kind == "error"
		if !observation.Failed {
			metrics, _ := native.Root().Lookup("amazon-bedrock-invocationMetrics")
			observation.Usage, err = observedBedrockUsage(metrics, invocationUsageNames, false, true)
			if err != nil {
				return observation, err
			}
			if observation.Usage.Value != nil {
				observation.Usage.Authoritative = observation.Usage.InputPresent && observation.Usage.OutputPresent
				observation.Terminal = true
			} else if observation.Kind == "message_start" || observation.Kind == "message_delta" {
				var usage oif.Value
				switch observation.Kind {
				case "message_start":
					message, _ := native.Root().Lookup("message")
					usage, _ = message.Lookup("usage")
				case "message_delta":
					usage, _ = native.Root().Lookup("usage")
				}
				observation.Usage, err = observedBedrockUsage(usage, anthropicUsageNames, true, true)
				if err != nil {
					return observation, err
				}
			} else {
				observation.Usage, err = observedGenericBedrockChunkUsage(native.Root())
				if err != nil {
					return observation, err
				}
			}
		}
	case "metadata":
		usage, _ := source.Root().Lookup("usage")
		observation.Usage, err = observedBedrockUsage(usage, converseUsageNames, false, true)
		if err != nil {
			return observation, err
		}
		observation.Usage.Authoritative = observation.Usage.InputPresent && observation.Usage.OutputPresent
	}
	return observation, nil
}

var genericPromptUsageNames = bedrockUsageNames{"prompt_tokens", "completion_tokens", "", "", "total_tokens"}

func observedGenericBedrockChunkUsage(root oif.Value) (BedrockUsageObservation, error) {
	if metadata, ok := root.Lookup("metadata"); ok && metadata.Kind() == oif.Object {
		if usage, ok := metadata.Lookup("usage"); ok && usage.Kind() == oif.Object {
			if obs, err := observedBedrockUsage(usage, converseUsageNames, false, true); err != nil || obs.Value != nil {
				return obs, err
			}
		}
	}
	if usage, ok := root.Lookup("usage"); ok && usage.Kind() == oif.Object {
		for _, candidate := range []struct {
			names     bedrockUsageNames
			anthropic bool
		}{
			{converseUsageNames, false},
			{genericPromptUsageNames, false},
			{anthropicUsageNames, true},
		} {
			if obs, err := observedBedrockUsage(usage, candidate.names, candidate.anthropic, true); err != nil || obs.Value != nil {
				return obs, err
			}
		}
	}
	if obs, err := observedNullableBedrockCounts(root, "prompt_token_count", "generation_token_count"); err != nil || obs.Value != nil {
		return obs, err
	}
	if obs, err := observedNullableBedrockCounts(root, "inputTextTokenCount", "outputTextTokenCount"); err != nil || obs.Value != nil {
		if err != nil || obs.OutputPresent {
			return obs, err
		}
		totalOut, hasTotalOut, err := observedBedrockCount(root, "totalOutputTextTokenCount", true)
		if err != nil {
			return BedrockUsageObservation{}, err
		}
		if hasTotalOut {
			if totalOut > math.MaxInt64-obs.Value.InputTokens {
				return BedrockUsageObservation{}, protocolError("usage count overflow")
			}
			obs.Value.OutputTokens = totalOut
			obs.Value.TotalTokens = obs.Value.InputTokens + totalOut
			obs.OutputPresent = true
		}
		return obs, nil
	}
	return observedNullableBedrockCounts(root, "inputTextTokenCount", "totalOutputTextTokenCount")
}

func observedNullableBedrockCounts(root oif.Value, inputName, outputName string) (BedrockUsageObservation, error) {
	input, hasInput, err := observedBedrockCount(root, inputName, true)
	if err != nil {
		return BedrockUsageObservation{}, err
	}
	output, hasOutput, err := observedBedrockCount(root, outputName, true)
	if err != nil {
		return BedrockUsageObservation{}, err
	}
	if !hasInput && !hasOutput {
		return BedrockUsageObservation{}, nil
	}
	if output > math.MaxInt64-input {
		return BedrockUsageObservation{}, protocolError("usage count overflow")
	}
	return BedrockUsageObservation{
		Value:         &wire.Usage{InputTokens: input, OutputTokens: output, TotalTokens: input + output},
		InputPresent:  hasInput,
		OutputPresent: hasOutput,
	}, nil
}
