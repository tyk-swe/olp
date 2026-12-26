package connectors

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func (c Config) TargetFamily(source wire.Format) (wire.Format, error) {
	p, err := c.profile()
	if err != nil {
		return "", err
	}
	operation := source.Operation()
	if !slices.Contains(p.Operations, operation) {
		return "", errors.New("operation is outside the selected provider profile")
	}
	switch operation {
	case "decision":
		switch p.OperationDialect(operation) {
		case "systemone":
			return wire.SystemOne, nil
		case "gemini-decisions":
			return wire.GeminiDecisions, nil
		case "openai-decisions":
			return wire.Decisions, nil
		}
	case "generation":
		if family, ok := generationFamily(p.OperationDialect("generation")); ok {
			return family, nil
		}
	case "token_count":
		switch p.Dialect {
		case "anthropic-messages":
			return wire.AnthropicCount, nil
		case "gemini-generate-content":
			return wire.GeminiCount, nil
		case "bedrock-converse":
			return wire.BedrockCount, nil
		default:
			return wire.InputTokens, nil
		}
	case "embeddings":
		switch p.Hosting {
		case "direct-gemini":
			return wire.GeminiEmbeddings, nil
		case "vertex-google":
			return wire.VertexEmbeddings, nil
		case "bedrock-converse":
			return wire.BedrockEmbeddings, nil
		default:
			return wire.Embeddings, nil
		}
	case "moderation":
		return wire.Moderation, nil
	case "ocr":
		if p.Hosting == "google-document-ai" {
			return wire.DocumentAIProcess, nil
		}
		return wire.OCR, nil
	case "search":
		return wire.Search, nil
	case "rerank":
		return wire.Rerank, nil
	case "bedrock_invoke":
		return wire.BedrockInvoke, nil
	}
	return "", errors.New("operation has no codec in the selected profile")
}

func generationFamily(dialect string) (wire.Format, bool) {
	switch dialect {
	case "openai-completions":
		return wire.Completions, true
	case "openai-chat":
		return wire.Chat, true
	case "openai-responses":
		return wire.Responses, true
	case "anthropic-messages":
		return wire.Anthropic, true
	case "gemini-generate-content":
		return wire.Gemini, true
	case "bedrock-converse":
		return wire.Bedrock, true
	case "mistral-fim":
		return wire.MistralFIM, true
	case "cohere-chat-v2":
		return wire.CohereChat, true
	}
	return "", false
}

func (c Config) WrapDocument(doc oif.Document, encodedWire wire.Format) (oif.Document, bool, error) {
	hosting := c.Hosting()
	if !envelopsMessages(hosting) {
		return doc, false, nil
	}
	if encodedWire != wire.Anthropic {
		return oif.Document{}, false, errors.New("Anthropic cloud profile requires the Messages dialect")
	}
	if !doc.Valid() || doc.Root().Kind() != oif.Object {
		return oif.Document{}, false, errors.New("cloud request must be a JSON object")
	}
	p, _ := c.profile()
	versionBytes, _ := json.Marshal(p.DialectRevision)
	version := string(versionBytes)
	root := doc.Root()
	prior, found := root.Lookup("anthropic_version")
	if found && prior.Raw() != version {
		return oif.Document{}, false, errors.New("native cloud version collides with the configured profile")
	}
	origin := oif.Origin("hosting_wrapper")
	reason := "model URL binding and required native API revision for " + hosting
	var changes []oif.Change
	if !found {
		changes = append(changes, oif.Change{
			Pointer: "/anthropic_version",
			Value:   version,
			Origin:  origin,
			Reason:  reason,
		})
	}
	if _, hasModel := root.Lookup("model"); hasModel {
		changes = append(changes, oif.Change{
			Pointer: "/model",
			Remove:  true,
			Origin:  origin,
			Reason:  reason,
		})
	}
	if hosting == "bedrock-anthropic-invoke" {
		if _, hasStream := root.Lookup("stream"); hasStream {
			changes = append(changes, oif.Change{
				Pointer: "/stream",
				Remove:  true,
				Origin:  origin,
				Reason:  reason,
			})
		}
	}
	if len(changes) == 0 {
		return doc, false, nil
	}
	wrapped, err := oif.Apply(doc, changes)
	if err != nil {
		return oif.Document{}, false, err
	}
	return wrapped, true, nil
}

func (c Config) WrapBody(body []byte, encodedWire wire.Format) ([]byte, error) {
	hosting := c.Hosting()
	if !envelopsMessages(hosting) {
		return body, nil
	}
	if encodedWire != wire.Anthropic {
		return nil, errors.New("Anthropic cloud profile requires the Messages dialect")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return nil, errors.New("cloud request must be a JSON object")
	}
	p, _ := c.profile()
	version, _ := json.Marshal(p.DialectRevision)
	if prior, found := fields["anthropic_version"]; found && string(prior) != string(version) {
		return nil, errors.New("native cloud version collides with the configured profile")
	}
	fields["anthropic_version"] = version
	delete(fields, "model")
	if hosting == "bedrock-anthropic-invoke" {
		delete(fields, "stream")
	}
	return json.Marshal(fields)
}
