package protocols

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type reasoningControls struct {
	effort  string
	budget  int64
	visible bool
}

func (r reasoningControls) active() bool {
	return r.effort != "" || r.budget > 0 || r.visible
}

func (r reasoningControls) off() bool { return r.effort == "none" }

// Reasoning levels are the vendor contract intersections documented at
// https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create,
// https://developers.openai.com/api/reference/resources/responses/methods/create,
// https://platform.claude.com/docs/en/api/messages/create, and
// https://ai.google.dev/api/generate-content, checked 2026-12-02.
func supportsReasoningLevel(family wire.Format, level string) bool {
	switch family {
	case wire.Chat, wire.Responses, wire.InputTokens:
		switch level {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			return true
		}
	case wire.Anthropic, wire.AnthropicCount:
		switch level {
		case "low", "medium", "high", "xhigh", "max":
			return true
		}
	case wire.Gemini, wire.GeminiStream, wire.GeminiCount:
		switch level {
		case "minimal", "low", "medium", "high", "xhigh":
			return true
		}
	}
	return false
}

func reasoningLevelError(path, level string) error {
	return requestError(path, fmt.Sprintf("The selected protocol cannot represent reasoning level %q", level))
}

func decodeReasoningLevel(v json.RawMessage, path string, family wire.Format) (string, error) {
	if !present(v) {
		return "", nil
	}
	var level string
	if err := json.Unmarshal(v, &level); err != nil {
		return "", requestError(path, "Reasoning effort must be a string")
	}
	if !supportsReasoningLevel(family, level) {
		return "", reasoningLevelError(path, level)
	}
	return level, nil
}

func decodeChatReasoning(v json.RawMessage, c *Generation) error {
	level, err := decodeReasoningLevel(v, "reasoning_effort", wire.Chat)
	if err != nil {
		return err
	}
	c.reasoning.effort = level
	c.reasoning.visible = level != "" && level != "none"
	return nil
}

func decodeResponsesReasoning(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	r, err := read(v, "/reasoning", c)
	if err != nil {
		return err
	}
	level, err := decodeReasoningLevel(r.take("effort"), "reasoning.effort", wire.Responses)
	if err != nil {
		return err
	}
	c.reasoning.effort = level
	if summary := r.take("summary"); present(summary) {
		var value string
		if err := json.Unmarshal(summary, &value); err != nil {
			return requestError("reasoning.summary", "Reasoning summary must be a string")
		}
		switch value {
		case "auto", "concise", "detailed":
		default:
			return requestError("reasoning.summary", fmt.Sprintf("The selected protocol cannot represent reasoning summary %q", value))
		}
	}
	r.finish()
	return nil
}

func decodeAnthropicReasoning(r *reader, c *Generation) error {
	if v := r.take("output_config"); present(v) {
		config, err := read(v, "/output_config", c)
		if err != nil {
			return err
		}
		level, err := decodeReasoningLevel(config.take("effort"), "output_config.effort", wire.Anthropic)
		if err != nil {
			return err
		}
		c.reasoning.effort = level
		config.finish()
	}
	if v := r.take("thinking"); present(v) {
		thinking, err := read(v, "/thinking", c)
		if err != nil {
			return err
		}
		kind := str(thinking.take("type"))
		switch kind {
		case "adaptive", "disabled":
		case "enabled":
			budget := thinking.take("budget_tokens")
			var value int64
			if err := json.Unmarshal(budget, &value); err != nil {
				return requestError("thinking.budget_tokens", "thinking.budget_tokens must be an integer")
			}
			// Anthropic requires enabled thinking budgets of at least 1024 tokens.
			// https://platform.claude.com/docs/en/build-with-claude/extended-thinking#budget-rules-and-tuning checked 2026-12-02.
			if value < 1024 {
				return requestError("thinking.budget_tokens", fmt.Sprintf("thinking.budget_tokens %d is below the minimum 1024", value))
			}
			c.reasoning.budget = value
		default:
			return unsupported("thinking.type")
		}
		if display := thinking.take("display"); present(display) {
			if kind != "adaptive" && kind != "enabled" {
				return unsupported("thinking.display")
			}
			switch str(display) {
			case "summarized", "omitted":
			default:
				return unsupported("thinking.display")
			}
		}
		thinking.finish()
	}
	return nil
}

func decodeGeminiReasoning(v json.RawMessage, c *Generation) error {
	if !present(v) {
		return nil
	}
	config, err := read(v, "/generationConfig/thinkingConfig", c)
	if err != nil {
		return err
	}
	levelValue := config.take("thinkingLevel")
	level := ""
	if present(levelValue) {
		if err := json.Unmarshal(levelValue, &level); err != nil {
			return requestError("generationConfig.thinkingConfig.thinkingLevel", "thinkingLevel must be a string")
		}
		if level != strings.ToLower(level) && level != strings.ToUpper(level) {
			return reasoningLevelError("generationConfig.thinkingConfig.thinkingLevel", level)
		}
		spelled := level
		level = strings.ToLower(level)
		if !supportsReasoningLevel(wire.Gemini, level) {
			return reasoningLevelError("generationConfig.thinkingConfig.thinkingLevel", spelled)
		}
	}
	budgetValue := config.take("thinkingBudget")
	budget := int64(0)
	if present(budgetValue) {
		if err := json.Unmarshal(budgetValue, &budget); err != nil {
			return requestError("generationConfig.thinkingConfig.thinkingBudget", "thinkingBudget must be an integer")
		}
		if budget < -1 {
			return requestError("generationConfig.thinkingConfig.thinkingBudget", "thinkingBudget must be positive, zero, or -1")
		}
	}
	if level != "" {
		c.reasoning.effort = level
		if budget > 0 {
			c.reasoning.budget = budget
		}
	} else if budget == 0 && present(budgetValue) {
		c.reasoning.effort = "none"
	} else if budget > 0 {
		c.reasoning.budget = budget
	}
	if include := config.take("includeThoughts"); present(include) {
		var visible bool
		if err := json.Unmarshal(include, &visible); err != nil {
			return requestError("generationConfig.thinkingConfig.includeThoughts", "includeThoughts must be a boolean")
		}
		c.reasoning.visible = visible && !c.reasoning.off()
	}
	config.finish()
	return nil
}

func mergeReasoningObject(out Object, key string, additions Object) error {
	if len(additions) == 0 {
		return nil
	}
	merged := Object{}
	if present(out[key]) {
		existing, err := object(out[key])
		if err != nil {
			return err
		}
		merged = existing
	}
	for key, value := range additions {
		merged[key] = value
	}
	out[key] = raw(merged)
	return nil
}

func (r reasoningControls) writeTo(out Object, family wire.Format) error {
	if !r.active() {
		return nil
	}
	if family == wire.AnthropicCount || family == wire.GeminiCount {
		return nil
	}
	if r.effort != "" && r.effort != "none" && !supportsReasoningLevel(family, r.effort) {
		path := "reasoning_effort"
		if family == wire.Responses || family == wire.InputTokens {
			path = "reasoning.effort"
		} else if family.Surface() == "anthropic" {
			path = "output_config.effort"
		} else if family.Surface() == "gemini" {
			path = "generationConfig.thinkingConfig.thinkingLevel"
		}
		return reasoningLevelError(path, r.effort)
	}
	switch family {
	case wire.Chat:
		if r.effort != "" {
			out["reasoning_effort"] = raw(r.effort)
		}
	case wire.Responses:
		reasoning := Object{}
		if r.effort != "" {
			reasoning["effort"] = raw(r.effort)
		}
		if r.visible && !r.off() {
			reasoning["summary"] = raw("auto")
		}
		if len(reasoning) != 0 {
			out["reasoning"] = raw(reasoning)
		}
	case wire.InputTokens:
		if r.effort != "" {
			out["reasoning"] = raw(Object{"effort": raw(r.effort)})
		}
	case wire.Anthropic:
		return r.writeAnthropic(out)
	case wire.Gemini:
		return r.writeGemini(out)
	}
	return nil
}

func (r reasoningControls) writeAnthropic(out Object) error {
	if r.off() {
		out["thinking"] = raw(Object{"type": raw("disabled")})
		return nil
	}
	thinking := Object{}
	config := Object{}
	if r.effort != "" {
		config["effort"] = raw(r.effort)
		thinking["type"] = raw("adaptive")
	} else if r.budget > 0 {
		thinking["type"] = raw("enabled")
		thinking["budget_tokens"] = raw(r.budget)
	}
	if r.visible {
		if !present(thinking["type"]) {
			thinking["type"] = raw("adaptive")
		}
		thinking["display"] = raw("summarized")
	}
	if len(thinking) != 0 {
		out["thinking"] = raw(thinking)
	}
	return mergeReasoningObject(out, "output_config", config)
}

func (r reasoningControls) writeGemini(out Object) error {
	thinking := Object{}
	if r.off() {
		thinking["thinkingBudget"] = raw(0)
	} else {
		if r.effort != "" {
			thinking["thinkingLevel"] = raw(strings.ToUpper(r.effort))
		} else if r.budget > 0 {
			thinking["thinkingBudget"] = raw(r.budget)
		}
		if r.visible {
			thinking["includeThoughts"] = raw(true)
		}
	}
	return mergeReasoningObject(out, "generationConfig", Object{"thinkingConfig": raw(thinking)})
}
