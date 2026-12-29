// Package protocols connects native wire codecs through the shared operation model.
// Source documents are retained for native calls; translation must account for
// every semantic request field before an upstream request can be dispatched.
package protocols

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

type Object = map[string]json.RawMessage

func object(data []byte) (Object, error) {
	fields, err := openai.ParseObject(data)
	if err != nil {
		return nil, requestError("", err.Error())
	}
	return fields, nil
}
func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
func str(v json.RawMessage) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		inner := v[1 : len(v)-1]
		if bytes.IndexByte(inner, '\\') < 0 {
			plain := true
			for i := range len(inner) {
				if inner[i] < 0x20 || inner[i] == '"' {
					plain = false
					break
				}
			}
			if plain {
				return string(inner)
			}
		}
	}
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}
func arr(v json.RawMessage) []json.RawMessage {
	var a []json.RawMessage
	_ = json.Unmarshal(v, &a)
	return a
}
func present(v json.RawMessage) bool {
	return len(v) > 0 && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

func requestError(field, message string) error {
	return &wire.RequestError{Code: "unsupported_parameter", Param: field, Message: message}
}
func protocolError(message string) error { return &wire.ProtocolError{Detail: message} }

// Parse validates a client envelope. Gemini's model and transport are path
// parameters, so body fields can never replace them.
func Parse(family wire.Format, data []byte, model string) (*wire.Request, error) {
	return parseEnvelope(family, data, model, "")
}

func ParseForModel(family wire.Format, data []byte, model string) (*wire.Request, error) {
	return parseEnvelope(family, data, model, model)
}

func parseEnvelope(family wire.Format, data []byte, model, expectedModel string) (*wire.Request, error) {
	if family.Surface() == "openai" {
		return openai.ParseForModel(family, data, expectedModel)
	}
	doc, err := ParseSource(family, data)
	if err != nil {
		return nil, err
	}
	return parseDocument(family, doc, model, expectedModel)
}

func ParseSource(family wire.Format, data []byte) (oif.Document, error) {
	if family.Surface() == "openai" {
		return openai.ParseSource(data)
	}
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 || trimmed[0] != '{' {
		return oif.Document{}, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one JSON object."}
	}
	doc, err := oif.ParseJSON(data, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return oif.Document{}, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one valid JSON object."}
	}
	return doc, nil
}

func ParseDocument(family wire.Format, doc oif.Document, model string) (*wire.Request, error) {
	return parseDocument(family, doc, model, "")
}

// ParseDocumentForModel validates the parsed request against the selected
// upstream model, with the same model semantics as ParseForModel.
func ParseDocumentForModel(family wire.Format, doc oif.Document, model string) (*wire.Request, error) {
	return parseDocument(family, doc, model, model)
}

// ValidateAnthropicValue validates an Anthropic request object already parsed
// into an oif.Value without reparsing or materializing a field map.
func ValidateAnthropicValue(family wire.Format, root oif.Value) error {
	if family.Surface() != "anthropic" {
		return requestError("", "expected an Anthropic protocol family")
	}
	_, _, err := validateAnthropicValue(family, root, "")
	return err
}

func validateAnthropicValue(family wire.Format, root oif.Value, expectedModel string) (string, bool, error) {
	if root.Kind() != oif.Object {
		return "", false, requestError("", "expected a JSON object")
	}
	model := chars(member(root, "model"))
	stream := false
	if sv := member(root, "stream"); wire.Present(sv) {
		if sv.Kind() != oif.Boolean {
			return "", false, requestError("stream", "stream must be a boolean")
		}
		stream = sv.Raw() == "true"
	}
	messages := member(root, "messages")
	if messages.Kind() != oif.Array || messages.Len() == 0 {
		return "", false, requestError("messages", "messages must be a non-empty array")
	}
	if family.Operation() == "generation" {
		mv := member(root, "max_tokens")
		if mv.Kind() != oif.Number {
			return "", false, requestError("max_tokens", "max_tokens must be a positive integer")
		}
		n, err := strconv.ParseInt(mv.Raw(), 10, 64)
		if err != nil || n < 1 {
			return "", false, requestError("max_tokens", "max_tokens must be a positive integer")
		}
	}
	if err := validateAnthropicControlsValue(root); err != nil {
		return "", false, err
	}
	for i := range messages.Len() {
		msg := messages.Elem(i)
		if msg.Kind() != oif.Object {
			return "", false, requestError("", "expected a JSON object")
		}
		if role := chars(member(msg, "role")); role != "user" && role != "assistant" && role != "system" {
			return "", false, requestError("messages.role", "Anthropic messages require user, assistant or system roles")
		}
		if !wire.Present(member(msg, "content")) {
			return "", false, requestError("messages.content", "message content is required")
		}
	}
	if (expectedModel == "" && !ids.ValidRouteSlug(model)) || (expectedModel != "" && model != expectedModel) {
		return "", false, requestError("model", "model must name a published route slug")
	}
	if family.Operation() != "generation" && stream {
		return "", false, requestError("stream", "token counting supports unary requests only")
	}
	return model, stream, nil
}

func validateAnthropicControlsValue(root oif.Value) error {
	for _, spec := range [...]struct {
		name     string
		min, max int64
	}{
		{"max_tokens", 1, 4294967295},
		{"top_k", 0, 2147483647},
	} {
		if v := member(root, spec.name); wire.Present(v) {
			n, ok := wire.ParseCount(v.Raw())
			if !ok || n < spec.min || n > spec.max {
				return requestError(spec.name, "expected an integer within the protocol range")
			}
		}
	}
	for _, spec := range [...]struct {
		name     string
		min, max float64
	}{
		{"temperature", 0, 2},
		{"top_p", 0, 1},
	} {
		if v := member(root, spec.name); wire.Present(v) {
			if v.Kind() != oif.Number {
				return requestError(spec.name, "numeric parameter is outside the protocol range")
			}
			n, err := strconv.ParseFloat(v.Raw(), 64)
			if err != nil || n < spec.min || n > spec.max {
				return requestError(spec.name, "numeric parameter is outside the protocol range")
			}
		}
	}
	return nil
}

func parseDocument(family wire.Format, doc oif.Document, model, expectedModel string) (*wire.Request, error) {
	if family.Surface() == "openai" {
		return openai.ParseDocumentForModel(family, doc, expectedModel)
	}
	if family.Surface() == "native" {
		return parseNativeGeneration(family, doc, model)
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, requestError("", "expected a JSON object")
	}
	if family.Surface() == "anthropic" {
		anthropicModel, stream, err := validateAnthropicValue(family, root, expectedModel)
		if err != nil {
			return nil, err
		}
		return wire.NewRequest(family, anthropicModel, stream, doc)
	}
	if err := validateGeminiValue(family, root, model, expectedModel); err != nil {
		return nil, err
	}
	return pathRequest(family, model, family == wire.GeminiStream, doc)
}

// ValidateGeminiValue validates a parsed request, including requests embedded
// in inline batches and JSONL rows, without copying or reparsing its source.
func ValidateGeminiValue(family wire.Format, root oif.Value, model string) error {
	if family != wire.Gemini && family != wire.GeminiStream && family != wire.GeminiCount {
		return requestError("", "expected a Gemini protocol family")
	}
	if root.Kind() != oif.Object {
		return requestError("", "expected a JSON object")
	}
	return validateGeminiValue(family, root, model, "")
}

func validateGeminiValue(family wire.Format, root oif.Value, model, expectedModel string) error {
	stream := family == wire.GeminiStream
	content := root
	if wrapped := member(root, "generateContentRequest"); wire.Present(wrapped) {
		if family != wire.GeminiCount || wire.Present(member(root, "contents")) {
			return requestError("generateContentRequest", "countTokens accepts either contents or generateContentRequest")
		}
		if wrapped.Kind() != oif.Object {
			return requestError("", "expected a JSON object")
		}
		content = wrapped
	}
	if err := validateGeminiControls(member(content, "generationConfig")); err != nil {
		return err
	}
	if err := validateGeminiContents(content); err != nil {
		return err
	}
	if (expectedModel == "" && !ids.ValidRouteSlug(model)) || (expectedModel != "" && model != expectedModel) {
		return requestError("model", "model must name a published route slug")
	}
	if family.Operation() != "generation" && stream {
		return requestError("stream", "token counting supports unary requests only")
	}
	return nil
}

func validateGeminiControls(config oif.Value) error {
	if !wire.Present(config) {
		return nil
	}
	if config.Kind() != oif.Object {
		return requestError("generationConfig", "generationConfig must be an object")
	}
	for _, spec := range [...]struct {
		name     string
		min, max int64
	}{
		{"maxOutputTokens", 1, 4294967295},
		{"candidateCount", 1, 65535},
		{"topK", 0, 2147483647},
	} {
		if v := member(config, spec.name); wire.Present(v) {
			n, ok := wire.Count(v)
			if !ok || n < spec.min || n > spec.max {
				return requestError("generationConfig."+spec.name, "expected an integer within the protocol range")
			}
		}
	}
	for _, spec := range [...]struct {
		name string
		max  float64
	}{{"temperature", 2}, {"topP", 1}} {
		if v := member(config, spec.name); wire.Present(v) {
			n, err := strconv.ParseFloat(v.Raw(), 64)
			if v.Kind() != oif.Number || err != nil || n < 0 || n > spec.max {
				return requestError("generationConfig."+spec.name, "numeric parameter is outside the protocol range")
			}
		}
	}
	return nil
}

func validateGeminiContents(content oif.Value) error {
	return validateGeminiContentsArray(member(content, "contents"))
}

func validateGeminiContentsArray(contents oif.Value) error {
	if contents.Kind() != oif.Array || contents.Len() == 0 {
		return requestError("contents", "contents must be a non-empty array")
	}
	for i := range contents.Len() {
		msg := contents.Elem(i)
		if msg.Kind() != oif.Object {
			return requestError("", "expected a JSON object")
		}
		parts := member(msg, "parts")
		if parts.Kind() != oif.Array || parts.Len() == 0 {
			return requestError("contents.parts", "content parts must be a non-empty array")
		}
	}
	return nil
}

// WireFamily selects the provider protocol while retaining the OpenAI endpoint
// hint where that connector promises native Responses support.
func WireFamily(kind, vendor string, source wire.Format) wire.Format {
	count := source.Operation() == "token_count"
	switch kind {
	case "anthropic":
		if count {
			return wire.AnthropicCount
		}
		return wire.Anthropic
	case "gemini", "vertex_ai":
		if count {
			return wire.GeminiCount
		}
		if source.Operation() == "embeddings" {
			if kind == "vertex_ai" {
				return wire.VertexEmbeddings
			}
			return wire.GeminiEmbeddings
		}
		return wire.Gemini
	case "bedrock":
		if count {
			return wire.BedrockCount
		}
		if source.Operation() == "embeddings" {
			return wire.BedrockEmbeddings
		}
		if source == wire.Rerank {
			return wire.BedrockRerank
		}
		return wire.Bedrock
	}
	if count {
		return wire.InputTokens
	}
	if source.Operation() == "embeddings" {
		return wire.Embeddings
	}
	if source == wire.Rerank {
		return wire.Rerank
	}
	if source.Operation() == "moderation" {
		return wire.Moderation
	}
	if source == wire.Responses && vendors.Speaks(vendor, "openai-responses") {
		return source
	}
	return wire.Chat
}

// Encode applies connector defaults before translation, and keeps native
// extensions byte-for-byte as JSON values. The caller always owns model and mode.
func Encode(r *wire.Request, kind, vendor, model string, defaults Object) ([]byte, wire.Format, error) {
	encodedWire := WireFamily(kind, vendor, r.Family)
	return EncodeTarget(r, encodedWire, kind, vendor, model, defaults)
}

// EncodeTarget honors an explicitly linked destination dialect. Unlike the
// kind-based family selector it cannot silently fall back from Responses to Chat.
func EncodeTarget(r *wire.Request, encodedWire wire.Format, kind, vendor, model string, defaults Object) ([]byte, wire.Format, error) {
	prepared, family, err := PrepareTarget(r, encodedWire, kind, vendor, model, defaults, false)
	if err != nil {
		return nil, family, err
	}
	return prepared.Document().Bytes(), family, nil
}

// generationOnlyDefaults are sampling, output and dialect generation controls
// that count endpoints (Anthropic count_tokens, OpenAI input_tokens) reject as
// unknown input.
var generationOnlyDefaults = []string{"max_tokens", "max_completion_tokens", "max_output_tokens", "temperature", "top_p", "top_k", "seed", "stop", "stop_sequences", "n", "presence_penalty", "frequency_penalty", "logprobs", "top_logprobs", "logit_bias", "stream_options", "response_format", "reasoning_effort", "verbosity", "service_tier", "generationConfig", "safetySettings", "toolConfig", "inferenceConfig", "additionalModelRequestFields", "additionalModelResponseFieldPaths"}

// countDefaults keeps generation-only provider defaults out of a token-count
// body. Gemini countTokens and Bedrock CountTokens accept only their input
// envelope (contents/generateContentRequest, input) at the top level, so no
// provider default may be merged beside it.
func countDefaults(encodedWire wire.Format, defaults Object) Object {
	if len(defaults) == 0 {
		return defaults
	}
	if encodedWire == wire.GeminiCount || encodedWire == wire.BedrockCount {
		return nil
	}
	out := maps.Clone(defaults)
	for _, key := range generationOnlyDefaults {
		delete(out, key)
	}
	return out
}

func encodeTransformed(r *wire.Request, encodedWire wire.Format, kind, vendor, model string, defaults Object, applied *[]oif.Provenance, providerFetchedDocuments bool, policy ReasoningPolicy) (oif.Document, wire.Format, error) {
	if r.Family == wire.Completions && encodedWire != wire.Completions {
		return encodeCompletionChat(r, encodedWire, kind, vendor, model, defaults, applied)
	}
	if encodedWire == wire.Completions && r.Family != wire.Completions {
		return oif.Document{}, encodedWire, unsupported("completions_mapping")
	}
	if r.Family.Operation() == "token_count" {
		defaults = countDefaults(encodedWire, defaults)
	}
	native := encodedWire == r.Family || (encodedWire == wire.Gemini && r.Family == wire.GeminiStream)
	_, shape, _ := vendors.Shape(vendor, r.Family.Operation())
	if native {
		doc, err := patchNativeTarget(r, vendor, model, shape, defaults, applied)
		return doc, encodedWire, err
	}
	f, err := prepareSourceFields(r, vendor, model, shape, defaults, false, applied)
	if err != nil {
		return oif.Document{}, encodedWire, err
	}
	var body string
	if r.Family == wire.Embeddings {
		encoded, family, err := encodeNativeEmbeddings(encodedWire, f, model)
		if err != nil {
			return oif.Document{}, family, err
		}
		body, encodedWire = string(encoded), family
	} else if r.Family == wire.Rerank && encodedWire == wire.BedrockRerank {
		encoded, err := encodeBedrockRerank(f, model)
		if err != nil {
			return oif.Document{}, encodedWire, err
		}
		body = string(encoded)
	} else {
		body, encodedWire, err = encodeTranslatedTarget(r, encodedWire, vendor, model, shape, f, defaults, applied, providerFetchedDocuments, policy)
		if err != nil {
			return oif.Document{}, encodedWire, err
		}
	}
	doc, err := oif.ParseJSONString(body, r.OIF().Document().Limits())
	return doc, encodedWire, err
}

// ParameterNames is used by strict routing policies. Delivery fields never
// become model requirements; nested native extensions remain affirmative facts.
func ParameterNames(r *wire.Request) []string {
	switch r.Family.Surface() {
	case "openai", "anthropic", "gemini":
	default:
		doc := r.Document()
		names := make([]string, 0, len(doc))
		for k, v := range doc {
			if k == "model" || k == "stream" || k == "stream_options" || !present(v) {
				continue
			}
			names = append(names, k)
		}
		return names
	}
	c, err := decodeGeneration(r.Family, r.Document())
	if err != nil {
		return []string{"unsupported_semantics"}
	}
	names := make([]string, 0, len(c.Parameters)+len(c.Extensions))
	for k := range c.Parameters {
		names = append(names, k)
	}
	if c.reasoning.effort != "" {
		names = append(names, "reasoning_effort")
	}
	if c.reasoning.budget > 0 {
		names = append(names, "reasoning_budget")
	}
	if c.reasoning.visible && r.Family.Surface() == "gemini" {
		names = append(names, "reasoning_visible")
	}
	if len(c.Tools) > 0 {
		names = append(names, "tools")
	}
	for _, p := range c.Extensions {
		if r.Family == wire.Completions && p == "/prompt" {
			continue // Validated native prompt forms are required input, not controls.
		}
		names = append(names, strings.TrimPrefix(p, "/"))
	}
	return names
}

func unsupported(path string) error {
	return requestError(path, fmt.Sprintf("The selected protocol cannot represent %s", path))
}

var schemaName = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

func jsonSchemaFormat(v json.RawMessage) (Object, error) {
	format, e := object(v)
	if e != nil {
		return nil, unsupported("response_format")
	}
	switch str(format["type"]) {
	case "text":
		return nil, nil
	case "json_schema":
		spec, e := object(format["json_schema"])
		if e != nil {
			return nil, unsupported("response_format")
		}
		name := str(spec["name"])
		if name == "" {
			spec["name"] = raw("response")
		} else if !schemaName.MatchString(name) {
			return nil, unsupported("response_format name")
		}
		if d := spec["description"]; present(d) {
			var s string
			if json.Unmarshal(d, &s) != nil {
				return nil, unsupported("response_format description")
			}
		}
		if s := spec["strict"]; present(s) {
			var b bool
			if json.Unmarshal(s, &b) != nil {
				return nil, unsupported("response_format strict")
			}
		}
		if _, e := object(spec["schema"]); e != nil {
			return nil, unsupported("response_format schema")
		}
		return spec, nil
	default:
		return nil, unsupported("response_format")
	}
}

func mergeDefaultsTracked(fields, defaults Object, applied *[]oif.Provenance) {
	record := func(path string) {
		if applied != nil {
			*applied = append(*applied, oif.Provenance{Pointer: path, Origin: oif.ProviderDefault, Reason: "absent caller field inherited provider default"})
		}
	}
	for key, value := range defaults {
		current, exists := fields[key]
		if !exists {
			fields[key] = value
			record(oif.Pointer("", key))
			continue
		}
		if key == "generationConfig" && present(current) {
			caller, e := object(current)
			fallback, err := object(value)
			if e == nil && err == nil {
				for k, v := range fallback {
					if _, ok := caller[k]; !ok {
						caller[k] = v
						record(oif.Pointer(oif.Pointer("", key), k))
					}
				}
				fields[key] = raw(caller)
			}
		}
	}
}

func EmbeddingEncoding(r *wire.Request, defaults Object) string {
	value := r.Field("encoding_format")
	if len(value) == 0 {
		value = defaults["encoding_format"]
	}
	return str(value)
}

func pathRequest(family wire.Format, model string, stream bool, doc oif.Document) (*wire.Request, error) {
	var changes []oif.Change
	for _, name := range []string{"model", "stream"} {
		if _, ok := doc.Root().Lookup(name); ok {
			changes = append(changes, oif.Change{Pointer: "/" + name, Remove: true, Origin: oif.IdentityBinding, Reason: "request path determines model and delivery"})
		}
	}
	clean, err := oif.Apply(doc, changes)
	if err != nil {
		return nil, err
	}
	return wire.NewRequest(family, model, stream, clean)
}
