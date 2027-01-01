package connectors

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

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
		headerBeta, hasBetaHeader := c.SemanticHeader("Anthropic-Beta")
		mergedBeta, writeBeta, err := bedrockAnthropicBeta(root, headerBeta, hasBetaHeader)
		if err != nil {
			return oif.Document{}, false, err
		}
		if writeBeta {
			encoded, err := json.Marshal(mergedBeta)
			if err != nil {
				return oif.Document{}, false, err
			}
			changes = append(changes, oif.Change{
				Pointer: "/anthropic_beta",
				Value:   string(encoded),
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

func bedrockAnthropicBeta(root oif.Value, header string, hasHeader bool) ([]string, bool, error) {
	var existingRaw []string
	var merged []string
	seen := map[string]bool{}

	existing, hasBeta := root.Lookup("anthropic_beta")
	if hasBeta {
		if existing.Kind() != oif.Array {
			return nil, false, errors.New("anthropic_beta must be a JSON array of non-empty strings")
		}
		existingRaw = make([]string, 0, existing.Len())
		for i := range existing.Len() {
			elem := existing.Elem(i)
			if elem.Kind() != oif.String {
				return nil, false, errors.New("anthropic_beta must be a JSON array of non-empty strings")
			}
			raw, ok := elem.Text()
			trimmed := strings.TrimSpace(raw)
			if !ok || trimmed == "" {
				return nil, false, errors.New("anthropic_beta must be a JSON array of non-empty strings")
			}
			existingRaw = append(existingRaw, raw)
			if !seen[trimmed] {
				seen[trimmed] = true
				merged = append(merged, trimmed)
			}
		}
	}

	if hasHeader {
		for token := range strings.SplitSeq(header, ",") {
			token = strings.TrimSpace(token)
			if token == "" || seen[token] {
				continue
			}
			seen[token] = true
			merged = append(merged, token)
		}
	}

	if len(merged) == 0 {
		return nil, false, nil
	}
	if hasBeta && slices.Equal(merged, existingRaw) {
		return merged, false, nil
	}
	return merged, true, nil
}
