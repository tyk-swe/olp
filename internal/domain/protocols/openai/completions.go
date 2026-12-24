package openai

import (
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

// Legacy completions have their own prompt and result grammar. Sharing the
// generation operation never makes a chat-only profile a native text endpoint.
func validateCompletions(r *wire.Request, fields map[string]json.RawMessage) error {
	for _, name := range []string{"background", "conversation", "previous_response_id", "input_file_id", "file_id"} {
		if _, present := fields[name]; present {
			return invalid(name, "Legacy completions do not accept retained state or resource references.")
		}
	}

	if !validCompletionPrompt(fields["prompt"]) {
		return invalid("prompt", "prompt must be text, text arrays, token IDs, or arrays of token IDs.")
	}
	for _, name := range []string{"max_tokens", "n", "best_of", "seed", "logprobs"} {
		if err := integerField(fields, name, name == "n" || name == "best_of"); err != nil {
			return err
		}
		if name == "logprobs" && len(fields[name]) > 0 && !isNull(fields[name]) {
			if _, ok := int64Field(fields, name); !ok {
				return invalid(name, "logprobs must be a non-negative integer.")
			}
		}
	}
	if n, ok := int64Field(fields, "max_tokens"); !ok && len(fields["max_tokens"]) > 0 && !isNull(fields["max_tokens"]) || ok && n < 0 {
		return invalid("max_tokens", "max_tokens must be a non-negative integer.")
	}
	for _, name := range []string{"temperature", "top_p", "presence_penalty", "frequency_penalty"} {
		if err := numberField(fields, name); err != nil {
			return err
		}
	}
	if value, exists := fields["echo"]; exists && !isNull(value) {
		var b bool
		if json.Unmarshal(value, &b) != nil {
			return invalid("echo", "echo must be a boolean.")
		}
	}
	if value, exists := fields["suffix"]; exists && !isNull(value) {
		var s string
		if json.Unmarshal(value, &s) != nil {
			return invalid("suffix", "suffix must be a string.")
		}
	}
	if raw, present := fields["stream_options"]; present && !isNull(raw) {
		options, err := object(raw)
		if err != nil {
			return invalid("stream_options", "stream_options must be an object.")
		}
		if raw, present := options["include_usage"]; present && !isNull(raw) {
			if json.Unmarshal(raw, &r.IncludeUsage) != nil {
				return invalid("stream_options.include_usage", "include_usage must be a boolean.")
			}
		}
	}
	return nil
}

func validCompletionPrompt(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil && !isNull(raw) {
		return true
	}
	if validEmbeddingInput(raw) && !isNull(raw) {
		return true
	}
	return false
}

// DecodeCompletions preserves native extension fields and lexical values while
// binding only model identity. Every candidate must have terminal evidence.
func DecodeCompletions(body []byte, route string) (*wire.Completion, error) {
	source, err := liftResult(wire.Completions, body)
	if err != nil {
		return nil, err
	}
	doc := source.Source()
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "completion is not an object"}
	}
	if errVal, present := root.Lookup("error"); present && errVal.Kind() != oif.Null {
		if e := errorObjectValue(errVal); e != nil {
			return nil, e
		}
	}
	choices, _ := root.Lookup("choices")
	if choices.Kind() != oif.Array || choices.Len() == 0 {
		return nil, &wire.ProtocolError{Detail: "completion has no choices"}
	}
	c := &wire.Completion{Native: source}
	if id, ok := wire.FieldString(root, "id"); ok {
		c.UpstreamID = strings.Clone(id)
	}
	if model, ok := wire.FieldString(root, "model"); ok {
		c.ProviderModel = strings.Clone(model)
	}
	seen := make(map[int64]bool, choices.Len())
	for i := range choices.Len() {
		choice := choices.Elem(i)
		if choice.Kind() != oif.Object {
			return nil, &wire.ProtocolError{Detail: "invalid completion choice"}
		}
		index, ok := wire.FieldCount(choice, "index")
		if !ok || seen[index] {
			return nil, &wire.ProtocolError{Detail: "completion indices must be unique non-negative integers"}
		}
		seen[index] = true
		textVal, hasText := choice.Lookup("text")
		text, ok := textVal.Text()
		if !hasText || !ok {
			return nil, &wire.ProtocolError{Detail: "completion text must be a string"}
		}
		reason := ""
		if reasonVal, present := choice.Lookup("finish_reason"); present && reasonVal.Kind() != oif.Null {
			var valid bool
			if reason, valid = reasonVal.Text(); !valid {
				return nil, &wire.ProtocolError{Detail: "completion finish_reason must be a string"}
			}
		}
		if reason == "" {
			reason = "stop"
		}
		if i == 0 {
			c.OutputText = text
			c.FinishReason = strings.Clone(reason)
		}
	}
	usageVal, _ := root.Lookup("usage")
	if c.Usage, err = chatUsageValue(usageVal); err != nil {
		return nil, err
	}
	if published, err := oif.ApplySorted(doc, []oif.Change{{Pointer: "/model", Value: wire.QuoteJSON(route), Origin: oif.IdentityBinding, Reason: "published response model"}}); err == nil {
		c.SetDocument(published)
	} else {
		c.SetBody(wire.SortedJSON(doc.Raw(), root, "model", wire.QuoteJSON(route), true, ""))
	}
	return c, nil
}
