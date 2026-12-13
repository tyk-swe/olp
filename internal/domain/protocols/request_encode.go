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

func prepareNativeOverlay(r *wire.Request, encodedWire wire.Format, vendor, model string, defaults Object, applied *[]oif.Provenance) (oif.Document, bool, error) {
	native := encodedWire == r.Family || (encodedWire == wire.Gemini && r.Family == wire.GeminiStream)
	if !native || r.Family == wire.Rerank {
		return oif.Document{}, false, nil
	}
	if r.Family.Operation() == "token_count" {
		defaults = countDefaults(encodedWire, defaults)
	}
	doc := r.OIF().Document()
	root := doc.Root()
	if root.Kind() != oif.Object {
		return oif.Document{}, false, nil
	}
	if r.Family == wire.GeminiCount && wire.Present(wire.Field(root, "generateContentRequest")) {
		return oif.Document{}, false, nil
	}
	if r.Family.Surface() == "openai" && (!r.IsValidated() || len(defaults) > 0) {
		return oif.Document{}, false, nil
	}
	if r.Family == wire.Chat && wire.Field(root, "max_tokens").Kind() != oif.Absent && wire.Field(root, "max_completion_tokens").Kind() != oif.Absent {
		return oif.Document{}, false, nil
	}
	_, shape, _ := vendors.Shape(vendor, r.Family.Operation())
	if len(defaults) > 0 {
		if _, hasGenCfg := defaults["generationConfig"]; hasGenCfg {
			return oif.Document{}, false, nil
		}
		if len(shape.Drop) > 0 || len(shape.Rewrites) > 0 {
			return oif.Document{}, false, nil
		}
	}
	if !isCompactAndHTMLSafe(doc.Raw()) {
		return oif.Document{}, false, nil
	}
	if err := refuseRewriteConflicts(shape, r); err != nil {
		return oif.Document{}, true, err
	}
	defaults = yieldDefaults(shape, r, defaults)
	if err := validateProfileValue(vendor, r.Family, root, defaults); err != nil {
		if r.Family == wire.Chat || r.Family == wire.Responses {
			return oif.Document{}, false, nil
		}
		return oif.Document{}, true, err
	}
	changes, overlayApplied, ok := buildNativeOverlayChanges(r, root, model, shape, defaults)
	if !ok {
		return oif.Document{}, false, nil
	}
	patched, err := oif.ApplySorted(doc, changes)
	if err == nil && applied != nil && len(overlayApplied) > 0 {
		*applied = append(*applied, overlayApplied...)
	}
	return patched, true, err
}

func isCompactAndHTMLSafe(s string) bool {
	inStr := false
	escaped := false
	for i := range len(s) {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			} else if c == '<' || c == '>' || c == '&' {
				return false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case ' ', '\t', '\r', '\n':
			return false
		}
	}
	return true
}

func buildNativeOverlayChanges(r *wire.Request, root oif.Value, model string, shape vendors.RequestShape, defaults Object) ([]oif.Change, []oif.Provenance, bool) {
	for _, rw := range shape.Rewrites {
		switch rw.From {
		case "model", "input", "stream_options":
			return nil, nil, false
		}
		switch rw.To {
		case "model", "input", "stream_options":
			return nil, nil, false
		}
	}
	changes := make([]oif.Change, 0, len(defaults)+len(shape.Drop)+len(shape.Rewrites)+3)
	var overlayApplied []oif.Provenance
	touched := make([]string, 0, 4)
	addChange := func(c oif.Change) bool {
		if slices.Contains(touched, c.Pointer) {
			return false
		}
		touched = append(touched, c.Pointer)
		changes = append(changes, c)
		return true
	}
	if r.Family.Surface() != "gemini" && !slices.Contains(shape.Drop, "model") {
		quoted, _ := json.Marshal(model)
		addChange(oif.Change{Pointer: "/model", Value: string(quoted), Origin: oif.TransformedMapping, Reason: "transformed route codec"})
	}
	if (r.Family == wire.Responses || r.Family == wire.InputTokens) && !slices.Contains(shape.Drop, "input") {
		if in, ok := root.Lookup("input"); ok && in.Kind() == oif.String {
			var b strings.Builder
			b.Grow(len(in.Raw()) + 64)
			b.WriteString(`[{"content":[{"text":`)
			b.WriteString(in.Raw())
			b.WriteString(`,"type":"input_text"}],"role":"user","type":"message"}]`)
			addChange(oif.Change{Pointer: "/input", Value: b.String(), Origin: oif.TransformedMapping, Reason: "transformed route codec"})
		}
	}
	if r.Stream && (r.Family == wire.Chat || r.Family == wire.Completions) && !slices.Contains(shape.Drop, "stream_options") {
		if opts, ok := root.Lookup("stream_options"); ok && opts.Kind() == oif.Object {
			if opts.Len() > 1 {
				return nil, nil, false
			}
			if opts.Len() == 0 {
				addChange(oif.Change{Pointer: "/stream_options", Value: `{"include_usage":true}`, Origin: oif.TransformedMapping, Reason: "transformed route codec"})
			} else if _, has := opts.Lookup("include_usage"); !has {
				return nil, nil, false
			} else {
				addChange(oif.Change{Pointer: "/stream_options/include_usage", Value: "true", Origin: oif.TransformedMapping, Reason: "transformed route codec"})
			}
		} else {
			addChange(oif.Change{Pointer: "/stream_options", Value: `{"include_usage":true}`, Origin: oif.TransformedMapping, Reason: "transformed route codec"})
		}
	}
	for key, val := range defaults {
		if _, exists := root.Lookup(key); !exists {
			if !addChange(oif.Change{Pointer: oif.Pointer("", key), Value: string(val), Origin: oif.ProviderDefault, Reason: "absent caller field inherited provider default"}) {
				return nil, nil, false
			}
			overlayApplied = append(overlayApplied, oif.Provenance{Pointer: oif.Pointer("", key), Origin: oif.ProviderDefault, Reason: "absent caller field inherited provider default"})
		}
	}
	for _, drop := range shape.Drop {
		if _, exists := root.Lookup(drop); exists {
			if !addChange(oif.Change{Pointer: oif.Pointer("", drop), Remove: true, Origin: oif.TransformedMapping, Reason: "transformed route codec"}) {
				return nil, nil, false
			}
		}
	}
	for _, unsupportedField := range shape.Unsupported {
		if _, exists := root.Lookup(unsupportedField); exists {
			if !addChange(oif.Change{Pointer: oif.Pointer("", unsupportedField), Remove: true, Origin: oif.TransformedMapping, Reason: "omitted unsupported vendor field"}) {
				return nil, nil, false
			}
		}
	}
	for _, rw := range shape.Rewrites {
		if slices.Contains(shape.Drop, rw.From) {
			continue
		}
		v, exists := root.Lookup(rw.From)
		if !exists {
			continue
		}
		val := v.Raw()
		if rw.Value != nil {
			val = string(rw.Value)
		}
		if !addChange(oif.Change{Pointer: oif.Pointer("", rw.To), Value: val, Origin: oif.TransformedMapping, Reason: "transformed route codec"}) {
			return nil, nil, false
		}
		if !addChange(oif.Change{Pointer: oif.Pointer("", rw.From), Remove: true, Origin: oif.TransformedMapping, Reason: "transformed route codec"}) {
			return nil, nil, false
		}
	}
	return changes, overlayApplied, true
}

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
	fields := omitUnsupportedFields(shape, f)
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
		return "", encodedWire, requestError(c.Extensions[0], "The selected provider cannot preserve request semantics at "+strings.Join(c.Extensions, ", "))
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
			if err != nil || u.Scheme != "https" || u.Hostname() == "" {
				return "", encodedWire, part.refusal("remote media requires an HTTPS URL")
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
	fields := omitUnsupportedFields(shape, out)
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
	var body strings.Builder
	if err := json.NewEncoder(&body).Encode(fields); err != nil {
		return "", err
	}
	return strings.TrimSuffix(body.String(), "\n"), nil
}
