package protocols

import (
	"encoding/json"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type ReasoningPolicy struct {
	Approximate    bool
	DefaultSummary bool
}

func SupportsReasoningSummary(metadata json.RawMessage) bool {
	var model struct {
		Parameters []string `json:"supported_parameters"`
	}
	return json.Unmarshal(metadata, &model) == nil && slices.ContainsFunc(model.Parameters, func(key string) bool {
		return key == "reasoning" || key == "reasoning_effort" || key == "reasoning_visible" || key == "thinking"
	})
}

func (r reasoningControls) forTarget(source, target wire.Format, policy ReasoningPolicy) reasoningControls {
	mapped := r
	if policy.Approximate {
		if source == wire.Anthropic && target != wire.Anthropic && r.budget > 0 && r.effort == "" {
			mapped.effort = budgetLevel(r.budget)
		}
		mapped.effort = nearestReasoning(target, mapped.effort)
	}
	if target == wire.Bedrock || target.Operation() != "generation" {
		return mapped
	}
	mapped.visible = !r.hidden && !r.disabled && !r.off() && (r.active() || r.adaptive || policy.DefaultSummary)
	return mapped
}

func (r reasoningControls) display(out Object, family wire.Format) error {
	if r.off() || r.disabled {
		return nil
	}
	switch family {
	case wire.Responses:
		cfg, err := optionalObject(out["reasoning"])
		if err != nil {
			return err
		}
		effort := str(cfg["effort"])
		if !r.hidden && (r.visible || effort != "") && effort != "none" && !present(cfg["summary"]) {
			return mergeReasoningObject(out, "reasoning", Object{"summary": raw("auto")})
		}
	case wire.Anthropic:
		cfg, err := optionalObject(out["thinking"])
		if err != nil {
			return err
		}
		mode := str(cfg["type"])
		if mode != "adaptive" && mode != "enabled" {
			return nil
		}
		if r.hidden {
			return mergeReasoningObject(out, "thinking", Object{"display": raw("omitted")})
		}
		if !present(cfg["display"]) {
			return mergeReasoningObject(out, "thinking", Object{"display": raw("summarized")})
		}
	case wire.Gemini:
		generation, err := optionalObject(out["generationConfig"])
		if err != nil {
			return err
		}
		cfg, err := optionalObject(generation["thinkingConfig"])
		if err != nil {
			return err
		}
		if !r.hidden && (r.visible || len(cfg) > 0) && !present(cfg["includeThoughts"]) && string(cfg["thinkingBudget"]) != "0" {
			if cfg == nil {
				cfg = Object{}
			}
			cfg["includeThoughts"] = raw(true)
			return mergeReasoningObject(out, "generationConfig", Object{"thinkingConfig": raw(cfg)})
		}
	}
	return nil
}

func budgetLevel(tokens int64) string {
	switch {
	case tokens < 4096:
		return "low"
	case tokens < 16384:
		return "medium"
	case tokens < 32768:
		return "high"
	default:
		return "xhigh"
	}
}

func nearestReasoning(target wire.Format, level string) string {
	levels := []string{"minimal", "low", "medium", "high", "xhigh", "max"}
	index := slices.Index(levels, level)
	if index < 0 || SupportsReasoningLevel(target, level) {
		return level
	}
	for _, candidate := range slices.Backward(levels[:index]) {
		if SupportsReasoningLevel(target, candidate) {
			return candidate
		}
	}
	for _, candidate := range levels[index+1:] {
		if SupportsReasoningLevel(target, candidate) {
			return candidate
		}
	}
	return level
}
