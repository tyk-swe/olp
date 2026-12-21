package protocols

import (
	"encoding/json"
	"fmt"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"maps"
	"slices"
	"strings"
)

func textInputs(raw json.RawMessage) ([]string, error) {
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return []string{single}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
		return nil, requestError("input", "Native embeddings require a non-empty string or string array input")
	}
	return list, nil
}

func embeddingInputCount(raw json.RawMessage) (int, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return 1, true
	}
	var texts []string
	if json.Unmarshal(raw, &texts) == nil {
		return len(texts), len(texts) > 0
	}
	var tokens []uint32
	if json.Unmarshal(raw, &tokens) == nil {
		return 1, len(tokens) > 0
	}
	var batches [][]uint32
	if json.Unmarshal(raw, &batches) == nil {
		return len(batches), len(batches) > 0
	}
	return 0, false
}

func contentPart(text string) json.RawMessage {
	return raw(map[string]any{"parts": []any{map[string]any{"text": text}}})
}

func encodeNativeEmbeddings(encodedWire wire.Format, f Object, model string) ([]byte, wire.Format, error) {
	inputs, err := textInputs(f["input"])
	if err != nil {
		return nil, encodedWire, err
	}
	dimensions := f["dimensions"]
	model = strings.TrimPrefix(model, "models/")
	switch encodedWire {
	case wire.GeminiEmbeddings:
		if len(inputs) > 100 {
			return nil, encodedWire, requestError("input", "Gemini embeddings accept at most 100 inputs")
		}
		if len(inputs) == 1 {
			body := Object{"content": contentPart(inputs[0])}
			if present(dimensions) {
				body["outputDimensionality"] = dimensions
			}
			encoded, err := json.Marshal(body)
			return encoded, encodedWire, err
		}
		requests := make([]Object, len(inputs))
		for i, text := range inputs {
			entry := Object{"model": raw("models/" + model), "content": contentPart(text)}
			if present(dimensions) {
				entry["outputDimensionality"] = dimensions
			}
			requests[i] = entry
		}
		encoded, err := json.Marshal(Object{"requests": raw(requests)})
		return encoded, wire.GeminiEmbeddingsBatch, err
	case wire.VertexEmbeddings:
		if len(inputs) > 250 {
			return nil, encodedWire, requestError("input", "Vertex embeddings accept at most 250 inputs")
		}
		instances := make([]Object, len(inputs))
		for i, text := range inputs {
			instances[i] = Object{"content": raw(text)}
		}
		body := Object{"instances": raw(instances)}
		parameters := Object{}
		if present(dimensions) {
			parameters["outputDimensionality"] = dimensions
		}
		if present(f["truncation"]) {
			parameters["autoTruncate"] = f["truncation"]
		}
		if len(parameters) > 0 {
			body["parameters"] = raw(parameters)
		}
		encoded, err := json.Marshal(body)
		return encoded, encodedWire, err
	case wire.BedrockEmbeddings:
		if len(inputs) != 1 {
			return nil, encodedWire, requestError("input", "Bedrock embeddings accept exactly one text input")
		}
		body := Object{"inputText": raw(inputs[0])}
		if present(dimensions) {
			body["dimensions"] = dimensions
		}
		if present(f["normalize"]) {
			body["normalize"] = f["normalize"]
		}
		encoded, err := json.Marshal(body)
		return encoded, encodedWire, err
	}
	return nil, encodedWire, requestError("operation", "The selected provider does not support embeddings")
}

// ApplyEmbeddingDefaults owns the native positions of embedding controls.
// Gemini batch controls belong to each request, never an invented batch-global
// field. Vertex parameters and other objects replace atomically when omitted.
func ApplyEmbeddingDefaults(prepared oif.Prepared, encodedWire wire.Format, defaults Object) (oif.Prepared, error) {
	if len(defaults) == 0 {
		return prepared, nil
	}
	if encodedWire != wire.GeminiEmbeddings && encodedWire != wire.GeminiEmbeddingsBatch && encodedWire != wire.VertexEmbeddings && encodedWire != wire.BedrockEmbeddings {
		return prepared, nil
	}
	body, err := object(prepared.Document().Bytes())
	if err != nil {
		return oif.Prepared{}, err
	}
	changes := []oif.Provenance{}
	apply := func(fields Object, prefix string) {
		for _, name := range slices.Sorted(maps.Keys(defaults)) {
			if _, present := fields[name]; present {
				continue
			}
			fields[name] = defaults[name]
			changes = append(changes, oif.Provenance{Pointer: prefix + "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1"), Origin: oif.ProviderDefault, Reason: "fill omitted native embedding control"})
		}
	}
	if encodedWire == wire.GeminiEmbeddingsBatch {
		var requests []json.RawMessage
		if json.Unmarshal(body["requests"], &requests) != nil {
			return oif.Prepared{}, protocolError("invalid Gemini embedding batch")
		}
		for i, raw := range requests {
			fields, err := object(raw)
			if err != nil {
				return oif.Prepared{}, err
			}
			apply(fields, fmt.Sprintf("/requests/%d", i))
			requests[i], _ = json.Marshal(fields)
		}
		body["requests"], _ = json.Marshal(requests)
	} else {
		apply(body, "")
	}
	if len(changes) == 0 {
		return prepared, nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return oif.Prepared{}, err
	}
	document, err := oif.ParseJSON(encoded, prepared.Document().Limits())
	if err != nil {
		return oif.Prepared{}, err
	}
	result, err := oif.PrepareDestination(prepared.Request(), prepared.Descriptor(), document, oif.ProviderDefault, "operation-owned native embedding defaults")
	if err != nil {
		return oif.Prepared{}, err
	}
	return result.WithProvenance(append(prepared.Provenance(), changes...)...), nil
}
