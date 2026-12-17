package protocols

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

func prepareSourceFields(r *wire.Request, vendor, model string, shape vendors.RequestShape, defaults Object, native bool, applied *[]oif.Provenance) (Object, error) {
	var f Object
	if r.Family.Surface() != "openai" {
		f = r.Document()
	}
	sourceDefaults := defaults
	if !native {
		sourceDefaults = nil
	}
	if err := refuseRewriteConflicts(shape, r); err != nil {
		return nil, err
	}
	sourceDefaults = yieldDefaults(shape, r, sourceDefaults)
	if r.Family.Surface() != "openai" {
		mergeDefaultsTracked(f, sourceDefaults, applied)
	} else {
		fields, provenance, err := openai.EncodeFieldsWithProvenance(r, model, sourceDefaults)
		*applied = append(*applied, provenance...)
		if err != nil {
			return nil, err
		}
		f = fields
	}
	if !native && r.Family.Operation() == wire.OperationGeneration {
		return f, nil
	}
	fields, err := omitUnsupportedFields(r.Family, shape, f)
	if err != nil {
		return nil, err
	}
	if err := validateProfile(vendor, r.Family, fields); err != nil {
		return nil, err
	}
	return fields, nil
}

func encodeNativeTarget(family wire.Format, vendor, model string, shape vendors.RequestShape, f Object) (string, error) {
	if family.Surface() != "gemini" {
		f["model"] = raw(model)
	} else if present(f["generateContentRequest"]) {
		nested, _ := object(f["generateContentRequest"])
		nested["model"] = raw("models/" + strings.TrimPrefix(model, "models/"))
		f["generateContentRequest"] = raw(nested)
	}
	if family == wire.Rerank {
		body, err := encodeRerank(vendor, f)
		return string(body), err
	}
	conform(shape, f)
	return encodeObject(f)
}

func encodeTranslatedTarget(r *wire.Request, encodedWire wire.Format, vendor, model string, shape vendors.RequestShape, f, defaults Object, applied *[]oif.Provenance, providerFetchedDocuments bool, policy ReasoningPolicy) (string, wire.Format, error) {
	switch r.Family {
	case wire.Chat, wire.Responses, wire.InputTokens, wire.Anthropic, wire.AnthropicCount, wire.Gemini, wire.GeminiStream, wire.GeminiCount:
	default:
		return "", encodedWire, unsupported("operation")
	}
	c, err := decodeGeneration(r.Family, f)
	if err != nil {
		return "", encodedWire, err
	}
	if len(c.Extensions) > 0 {
		return "", encodedWire, unsupported(slices.Min(c.Extensions))
	}
	for _, m := range c.Messages {
		for _, part := range m.Parts {
			if part.URL == "" || part.Kind == PartImage || part.Kind == PartText {
				continue
			}
			if err := part.validateSource(); err != nil {
				return "", encodedWire, err
			}
			if !providerFetchedDocuments {
				return "", encodedWire, part.refusal("enable provider_fetched_documents on the route or send the input inline")
			}
			u, err := url.Parse(part.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
				return "", encodedWire, part.refusal("remote media requires an HTTP or HTTPS URL")
			}
		}
	}
	c.Stream = r.Stream
	c.reasoning = c.reasoning.forTarget(r.Family, encodedWire, policy)
	if encodedWire == wire.Anthropic && !present(c.Parameters["max_output_tokens"]) {
		if !slices.Contains(c.suppressedDefaults, "max_output_tokens") {
			c.Parameters["max_output_tokens"] = defaults["max_tokens"]
			if present(defaults["max_tokens"]) {
				*applied = append(*applied, oif.Provenance{Pointer: "/max_tokens", Origin: oif.ProviderDefault, Reason: "absent translated token control inherited native provider default"})
			}
		}
	}
	out, err := encodeGeneration(c, encodedWire, model, r.Family.Operation())
	if err != nil {
		return "", encodedWire, err
	}
	targetDefaults := Object{}
	maps.Copy(targetDefaults, defaults)
	if present(c.Parameters["max_output_tokens"]) {
		delete(targetDefaults, "max_tokens")
		delete(targetDefaults, "max_completion_tokens")
		delete(targetDefaults, "max_output_tokens")
	}
	for _, parameter := range c.suppressedDefaults {
		removeTranslatedDefault(targetDefaults, encodedWire, parameter)
	}
	mergeDefaultsTracked(out, targetDefaults, applied)
	if err := c.reasoning.display(out, encodedWire); err != nil {
		return "", encodedWire, err
	}
	conform(shape, out)
	fields, err := omitUnsupportedFields(encodedWire, shape, out)
	if err != nil {
		return "", encodedWire, err
	}
	if err := validateProfile(vendor, encodedWire, fields); err != nil {
		return "", encodedWire, err
	}
	encoded, err := encodeObject(fields)
	return encoded, encodedWire, err
}

func removeTranslatedDefault(defaults Object, target wire.Format, parameter string) {
	if len(defaults) == 0 {
		return
	}
	name := parameter
	var envelope string
	var fields []paramPair
	switch target {
	case wire.Gemini, wire.GeminiCount:
		envelope, fields = "generationConfig", geminiParams[:]
		if control, ok := geminiNeutralControls[parameter]; ok {
			name = control.wire
		}
	case wire.Bedrock, wire.BedrockCount:
		envelope, fields = "inferenceConfig", bedrockInferenceParams[:]
	case wire.Anthropic, wire.AnthropicCount:
		fields = anthropicParams[:]
	}
	if envelope == "" && parameter == "max_output_tokens" {
		delete(defaults, "max_tokens")
		delete(defaults, "max_completion_tokens")
		delete(defaults, "max_output_tokens")
		return
	}
	for _, pair := range fields {
		if pair.canonical == parameter {
			name = pair.wire
			break
		}
	}
	if envelope == "" {
		delete(defaults, name)
		return
	}
	nested, err := object(defaults[envelope])
	if err != nil {
		return
	}
	if _, exists := nested[name]; !exists {
		return
	}
	delete(nested, name)
	if len(nested) == 0 {
		delete(defaults, envelope)
	} else {
		defaults[envelope] = raw(nested)
	}
}

func encodeObject(fields Object) (string, error) {
	encoded, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}
