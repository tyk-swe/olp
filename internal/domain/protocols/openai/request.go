package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func invalid(param, message string) error {
	return &wire.RequestError{Code: "invalid_value", Message: message, Param: param}
}

func Parse(family wire.Format, data []byte) (*wire.Request, error) {
	return ParseForModel(family, data, "")
}

func ParseForModel(family wire.Format, data []byte, model string) (*wire.Request, error) {
	doc, err := ParseSource(data)
	if err != nil {
		return nil, err
	}
	return ParseDocumentForModel(family, doc, model)
}

func ParseSource(data []byte) (oif.Document, error) {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return oif.Document{}, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	doc, err := oif.ParseJSON(data, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return oif.Document{}, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	return doc, nil
}

func ParseDocumentForModel(family wire.Format, doc oif.Document, model string) (*wire.Request, error) {
	return parseDocument(family, doc, model)
}

func parseDocument(family wire.Format, doc oif.Document, expectedModel string) (*wire.Request, error) {
	var read []string
	switch family {
	case wire.Chat:
		read = []string{"messages", "tools", "stream_options", "response_format"}
	case wire.Responses, wire.InputTokens:
		read = []string{"input", "tools"}
	}
	fields := doc.FieldsWithout(read...)
	if fields == nil {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	r, err := wire.NewRequest(family, "", false, doc)
	if err != nil {
		return nil, err
	}
	if err := validateFields(r, fields, doc.Root(), expectedModel); err != nil {
		return nil, err
	}

	r = r.Validated()
	return r, nil
}

func validateFields(r *wire.Request, fields map[string]json.RawMessage, doc oif.Value, expectedModel string) error {
	family := r.Family
	r.Stream, r.IncludeUsage = false, false
	model, ok := stringField(fields, "model")
	if !ok {
		return &wire.RequestError{Code: "missing_required_parameter", Message: "model must name a published route.", Param: "model"}
	}
	if (expectedModel == "" && !ids.ValidRouteSlug(model)) || (expectedModel != "" && model != expectedModel) {
		return invalid("model", "model must name a published route slug; provider-qualified names are not accepted.")
	}
	r.Route = model
	var err error
	if raw, present := fields["stream"]; present && !isNull(raw) {
		if err := json.Unmarshal(raw, &r.Stream); err != nil {
			return invalid("stream", "stream must be a boolean.")
		}
	}
	switch family {
	case wire.Completions:
		err = validateCompletions(r, fields)
	case wire.Chat:
		err = validateChat(r, fields, doc)
	case wire.Responses, wire.InputTokens:
		err = validateResponses(fields, doc)
	case wire.Embeddings, wire.Moderation:
		if raw, ok := fields["input"]; !ok || isNull(raw) {
			err = invalid("input", "input is required.")
		} else if _, ok := stringField(fields, "input"); !ok {
			if items, ok := arrayField(fields, "input"); !ok || len(items) == 0 {
				err = invalid("input", "input must be text or a non-empty array.")
			}
		}
		if family == wire.Embeddings {
			if !validEmbeddingInput(fields["input"]) {
				err = invalid("input", "Embedding input must be text, text arrays, token IDs, or batches of token IDs.")
			}
			if e := integerField(fields, "dimensions", true); e != nil {
				err = e
			}
			if raw, present := fields["encoding_format"]; present && !isNull(raw) {
				if format, ok := stringField(fields, "encoding_format"); !ok || (format != "float" && format != "base64") {
					err = invalid("encoding_format", `encoding_format must be "float" or "base64".`)
				}
			}
		}
	case wire.Rerank:
		err = validateRerank(fields)
	default:
		return errors.New("unknown request family")
	}
	if err != nil {
		return err
	}
	if family.Operation() != wire.OperationGeneration && r.Stream {
		return invalid("stream", "This operation supports unary requests only.")
	}
	if raw, present := fields["top_logprobs"]; present && !isNull(raw) {
		if _, ok := int64Field(fields, "top_logprobs"); !ok {
			return invalid("top_logprobs", "top_logprobs must be a non-negative integer.")
		}
	}
	return nil
}

func validateChat(r *wire.Request, fields map[string]json.RawMessage, doc oif.Value) error {
	if err := validateChatMessages(fields, doc); err != nil {
		return err
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens", "n", "seed"} {
		if err := integerField(fields, name, name != "seed"); err != nil {
			return err
		}
	}
	if hasNonNullField(fields, "max_tokens") && hasNonNullField(fields, "max_completion_tokens") {
		return invalid("max_completion_tokens", "max_tokens and max_completion_tokens cannot both be set.")
	}
	for _, name := range []string{"temperature", "top_p", "presence_penalty", "frequency_penalty"} {
		if err := numberField(fields, name); err != nil {
			return err
		}
	}
	opts, valid := lookupValue(fields, doc, "stream_options")
	if !valid {
		return invalid("stream_options", "stream_options must be an object.")
	}
	if wire.Present(opts) {
		if opts.Kind() != oif.Object {
			return invalid("stream_options", "stream_options must be an object.")
		}
		if inc := wire.Field(opts, "include_usage"); wire.Present(inc) {
			switch inc.Raw() {
			case "true":
				r.IncludeUsage = true
			case "false":
				r.IncludeUsage = false
			default:
				return invalid("stream_options.include_usage", "include_usage must be a boolean.")
			}
		}
	}
	if err := toolsField(fields, doc); err != nil {
		return err
	}
	rf, valid := lookupValue(fields, doc, "response_format")
	if !valid || (wire.Present(rf) && rf.Kind() != oif.Object) {
		return invalid("response_format", "response_format must be an object.")
	}
	return nil
}

func validateChatMessages(fields map[string]json.RawMessage, doc oif.Value) error {
	messages, valid := lookupValue(fields, doc, "messages")
	if !valid || messages.Kind() != oif.Array || messages.Len() == 0 {
		return &wire.RequestError{Code: "missing_required_parameter", Message: "messages must be a non-empty array.", Param: "messages"}
	}
	for i := range messages.Len() {
		message := messages.Elem(i)
		if message.Kind() != oif.Object {
			return invalid(fmt.Sprintf("messages[%d]", i), "Each message must be an object.")
		}
		role, _ := message.Lookup("role")
		if text, ok := role.Chars(); !ok || text == "" {
			return invalid(fmt.Sprintf("messages[%d].role", i), "Each message needs a role.")
		}
	}
	return nil
}

func toolsField(fields map[string]json.RawMessage, doc oif.Value) error {
	tools, valid := lookupValue(fields, doc, "tools")
	if !valid {
		return invalid("tools", "tools must be an array.")
	}
	if !wire.Present(tools) {
		return nil
	}
	if tools.Kind() != oif.Array {
		return invalid("tools", "tools must be an array.")
	}
	for i := range tools.Len() {
		if tools.Elem(i).Kind() != oif.Object {
			return invalid(fmt.Sprintf("tools[%d]", i), "Each tool must be an object.")
		}
	}
	return nil
}

func lookupValue(fields map[string]json.RawMessage, doc oif.Value, name string) (oif.Value, bool) {
	if raw, present := fields[name]; present {
		parsed, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true})
		if err != nil {
			return oif.Value{}, false
		}
		return parsed.Root(), true
	}
	if doc.Kind() == oif.Object {
		value, _ := doc.Lookup(name)
		return value, true
	}
	return oif.Value{}, true
}

func integerField(fields map[string]json.RawMessage, name string, positive bool) error {
	raw, present := fields[name]
	if !present || isNull(raw) {
		return nil
	}
	n, ok := wire.ParseIntegralInt64(raw)
	if !ok || (positive && n < 1) {
		return invalid(name, name+" must be a positive integer.")
	}
	return nil
}

func numberField(fields map[string]json.RawMessage, name string) error {
	raw, present := fields[name]
	if !present || isNull(raw) {
		return nil
	}
	if _, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64); err != nil {
		return invalid(name, name+" must be a number.")
	}
	return nil
}

func ValidateWithChanges(r *wire.Request, set map[string]json.RawMessage, remove map[string]bool) error {
	doc := r.OIF().Document()
	var read []string
	switch r.Family {
	case wire.Chat:
		read = []string{"messages", "tools", "stream_options", "response_format"}
	case wire.Responses, wire.InputTokens:
		read = []string{"input", "tools"}
	}
	fields := doc.FieldsWithout(read...)
	if fields == nil {
		return &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	for name := range remove {
		delete(fields, name)
	}
	maps.Copy(fields, set)
	validation := *r
	return validateFields(&validation, fields, doc.Root(), "")
}

func EncodeFieldsWithProvenance(r *wire.Request, upstreamModel string, defaults map[string]json.RawMessage) (map[string]json.RawMessage, []oif.Provenance, error) {
	var provenance []oif.Provenance
	fields, err := encodeFields(r, upstreamModel, defaults, func(name string) {
		provenance = append(provenance, oif.Provenance{Pointer: oif.Pointer("", name), Origin: oif.ProviderDefault, Reason: "absent caller field inherited provider default"})
	})
	return fields, provenance, err
}
func encodeFields(r *wire.Request, upstreamModel string, defaults map[string]json.RawMessage, applied func(string)) (map[string]json.RawMessage, error) {
	fields := r.Document()
	out := withProviderDefaults(fields, defaults)
	if r.Family == wire.Chat {
		maxTokens, hasMax := fields["max_tokens"]
		maxCompletion, hasMaxCompletion := fields["max_completion_tokens"]
		switch {
		case hasMax && !isNull(maxTokens) && hasMaxCompletion && !isNull(maxCompletion):
			return nil, invalid("max_completion_tokens", "max_tokens and max_completion_tokens cannot both be set.")
		case hasMaxCompletion && (!hasMax || !isNull(maxCompletion)):
			delete(out, "max_tokens")
		case hasMax:
			delete(out, "max_completion_tokens")
		}
	}

	if r.Family == wire.Responses || r.Family == wire.InputTokens {
		for _, name := range []string{"previous_response_id", "conversation", "background", "store"} {
			if _, injected := defaults[name]; injected {
				if _, caller := fields[name]; !caller {
					return nil, &wire.RequestError{Code: "unsupported_stateful_reference", Message: "Provider defaults cannot supply " + name + ".", Param: name}
				}
			}
		}
	}
	if applied != nil {
		for name := range defaults {
			_, caller := fields[name]
			_, retained := out[name]
			if !caller && retained {
				applied(name)
			}
		}
	}
	if len(defaults) > 0 || !r.IsValidated() {
		validation := *r
		if err := validateFields(&validation, out, oif.Value{}, ""); err != nil {
			return nil, err
		}
	}
	model, err := json.Marshal(upstreamModel)
	if err != nil {
		return nil, err
	}
	out["model"] = model
	if r.Family == wire.Responses || r.Family == wire.InputTokens {
		if text, ok := stringField(out, "input"); ok {
			out["input"], _ = json.Marshal([]map[string]any{{
				"type": "message", "role": "user",
				"content": []map[string]string{{"type": "input_text", "text": text}},
			}})
		}
	}
	if r.Stream && (r.Family == wire.Chat || r.Family == wire.Completions) {
		options := map[string]json.RawMessage{}
		if raw, present := out["stream_options"]; present && !isNull(raw) {
			if options, err = object(raw); err != nil {
				return nil, err
			}
		}
		options["include_usage"] = json.RawMessage("true")
		if out["stream_options"], err = json.Marshal(options); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func withProviderDefaults(fields, defaults map[string]json.RawMessage) map[string]json.RawMessage {
	if fields != nil && len(defaults) == 0 {
		return fields
	}
	out := make(map[string]json.RawMessage, len(fields)+len(defaults))
	for name, value := range defaults {
		if _, exists := fields[name]; !exists {
			out[name] = bytes.Clone(value)
		}
	}
	maps.Copy(out, fields)
	return out
}

func ParseObject(data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) == nil && fields != nil {
		return fields, nil
	}
	return explainedObject(data)
}

func object(data []byte) (map[string]json.RawMessage, error) { return ParseObject(data) }

func explainedObject(data []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return nil, errors.New("expected a JSON object")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one JSON document")
	}
	return fields, nil
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

func hasNonNullField(fields map[string]json.RawMessage, name string) bool {
	raw, present := fields[name]
	return present && !isNull(raw)
}

func stringField(fields map[string]json.RawMessage, name string) (string, bool) {
	raw, present := fields[name]
	if !present || isNull(raw) {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func arrayField(fields map[string]json.RawMessage, name string) ([]json.RawMessage, bool) {
	raw, present := fields[name]
	if !present {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, false
	}
	return items, true
}

func int64Field(fields map[string]json.RawMessage, name string) (int64, bool) {
	raw, present := fields[name]
	if !present || isNull(raw) {
		return 0, false
	}
	n, ok := wire.ParseIntegralInt64(raw)
	if !ok || n < 0 {
		return 0, false
	}
	return n, true
}
