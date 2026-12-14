package protocols

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// Features are the request properties a route selector can test, read from
// the shared and native fields of any generation dialect.
type Features struct {
	Tools            bool
	StructuredOutput bool
	// Modalities are the kinds of input parts, in a fixed order: text, image,
	// audio, video and file.
	Modalities []string
	// ReasoningEffort is the effort level the caller named, lowercased.
	ReasoningEffort string
}

func RequestModalities() []string {
	return []string{"text", "image", "audio", "video", "file"}
}

// RequestFeatures reads the features of a generation request. A request the
// generation model cannot represent reports what its raw fields show.
func RequestFeatures(r *wire.Request) Features {
	var f Features
	modalities := RequestModalities()
	fields := r.Document()
	rawFields := fields
	if r.Family.Surface() == "gemini" {
		if unwrapped := geminiGenerationFields(fields); unwrapped != nil {
			rawFields = unwrapped
		}
	}
	f.Tools = len(arr(rawFields["tools"])) > 0 || len(arr(rawFields["functions"])) > 0
	f.StructuredOutput = structured(fields["response_format"])
	seen := make([]bool, len(modalities))
	c, err := decodeGeneration(r.Family, fields)
	if err == nil {
		f.Tools = f.Tools || len(c.Tools) > 0
		f.StructuredOutput = f.StructuredOutput || structured(c.Parameters["response_format"])
		for _, message := range c.Messages {
			for _, part := range message.Parts {
				if i := slices.Index(modalities, partModality(part)); i >= 0 {
					seen[i] = true
				}
			}
		}
	} else if nativeGenerationHasText(r) {
		seen[slices.Index(modalities, "text")] = true
	}
	// Native audio and file parts are valid even when the generation codec
	// retains them only as extensions.
	recordPart := func(value json.RawMessage) {
		part, _ := object(value)
		var modality string
		switch str(part["type"]) {
		case "input_audio", "audio":
			modality = "audio"
		case "file", "input_file", "document":
			if err != nil {
				modality = "file"
			}
		}
		if i := slices.Index(modalities, modality); i >= 0 {
			seen[i] = true
		}
	}
	for _, message := range append(arr(fields["messages"]), arr(fields["input"])...) {
		recordPart(message)
		item, _ := object(message)
		for _, part := range arr(item["content"]) {
			recordPart(part)
		}
	}
	for i, name := range modalities {
		if seen[i] {
			f.Modalities = append(f.Modalities, name)
		}
	}
	if err == nil {
		f.ReasoningEffort = c.reasoning.effort
	} else {
		f.ReasoningEffort = strings.ToLower(reasoningEffort(r.Family.Surface(), fields))
	}
	return f
}

// RequestText is the text a classifier judges: the text parts of the request's
// last user turn, cut to at most limit bytes on a character boundary. It is
// empty when the request has no user text the generation model can represent.
func RequestText(r *wire.Request, limit int) string {
	return lastUserText(r, limit, false)
}

func lastUserText(r *wire.Request, limit int, skipEmpty bool) string {
	c, err := decodeGeneration(r.Family, r.Document())
	if err != nil {
		return ""
	}
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if c.Messages[i].Role != "user" {
			continue
		}
		var texts []string
		for _, part := range c.Messages[i].Parts {
			if part.Text != "" {
				texts = append(texts, part.Text)
			}
		}
		text := strings.Join(texts, "\n")
		if skipEmpty && text == "" {
			continue
		}
		if len(text) > limit {
			text = strings.ToValidUTF8(text[:limit], "")
		}
		return text
	}
	return ""
}

func structured(format json.RawMessage) bool {
	fields, err := object(format)
	if !present(format) || err != nil {
		return false
	}
	kind := str(fields["type"])
	return kind == "json_schema" || kind == "json_object"
}

func partModality(p Part) string {
	if p.Kind == PartDocument {
		return "file"
	}
	return string(p.Kind)
}

// reasoningEffort is the effort a request names in its dialect, including the
// spellings that disable reasoning.
func reasoningEffort(surface string, fields Object) string {
	switch surface {
	case "openai":
		if present(fields["reasoning_effort"]) {
			return str(fields["reasoning_effort"])
		}
		return str(nestedField(fields, "reasoning", "effort"))
	case "anthropic":
		if effort := str(nestedField(fields, "output_config", "effort")); effort != "" {
			return effort
		}
		if str(nestedField(fields, "thinking", "type")) == "disabled" {
			return "none"
		}
		return ""
	default:
		unwrapped := geminiGenerationFields(fields)
		if unwrapped == nil {
			return ""
		}
		if level := str(nestedField(unwrapped, "generationConfig", "thinkingConfig", "thinkingLevel")); level != "" {
			return level
		}
		budgetValue := nestedField(unwrapped, "generationConfig", "thinkingConfig", "thinkingBudget")
		var budget int64
		if present(budgetValue) && json.Unmarshal(budgetValue, &budget) == nil && budget == 0 {
			return "none"
		}
		return ""
	}
}

func geminiGenerationFields(fields Object) Object {
	wrapped := fields["generateContentRequest"]
	if !present(wrapped) {
		return fields
	}
	nested, err := object(wrapped)
	if err != nil {
		return nil
	}
	return nested
}

func nestedField(fields Object, path ...string) json.RawMessage {
	value := fields[path[0]]
	for _, key := range path[1:] {
		nested, err := object(value)
		if err != nil {
			return nil
		}
		value = nested[key]
	}
	return value
}
