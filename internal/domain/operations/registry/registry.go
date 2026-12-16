package registry

import (
	"slices"

	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/operations/classification"
	"github.com/tyk-swe/olp/internal/domain/operations/decision"
	"github.com/tyk-swe/olp/internal/domain/operations/embeddings"
	"github.com/tyk-swe/olp/internal/domain/operations/ocr"
	"github.com/tyk-swe/olp/internal/domain/operations/rerank"
	"github.com/tyk-swe/olp/internal/domain/operations/search"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var catalog, catalogError = builtins()

func Catalog() operations.Registry { return catalog }

func Validate() error { return catalogError }

func builtins() (operations.Registry, error) {
	dialects := slices.Concat(embeddings.Definitions(), rerank.Definitions(), classification.Definitions(), tokenization.Definitions(), decision.Definitions(), ocr.Definitions(), search.Definitions())
	return operations.NewRegistry(dialects, slices.Concat(embeddings.Mappings(), rerank.Mappings(), decision.Mappings(), search.Mappings(), ocr.Mappings()))
}

type Policy struct {
	TransformedUnary bool
	CacheEligible    bool
	BoundedWork      bool
}

func PolicyFor(operation string) Policy {
	switch operation {
	case "decision", "ocr":
		return Policy{TransformedUnary: true}
	case "search":
		return Policy{TransformedUnary: true, BoundedWork: true}
	default:
		return Policy{CacheEligible: true, BoundedWork: true}
	}
}

func Lookup(id string) (operations.Dialect, bool) { return catalog.Lookup(id, operations.Revision) }

var unaryIngress = map[wire.Format]struct {
	id          string
	alternative bool
}{
	wire.Decisions:             {id: decision.OpenAI},
	wire.SystemOne:             {id: decision.SystemOne, alternative: true},
	wire.GeminiDecisions:       {id: decision.Gemini},
	wire.Embeddings:            {id: "openai-embeddings"},
	wire.GeminiEmbeddings:      {id: "gemini-embeddings"},
	wire.GeminiEmbeddingsBatch: {id: "gemini-batch-embeddings", alternative: true},
	wire.Rerank:                {id: "rerank"},
	wire.Moderation:            {id: "openai-moderation"},
	wire.OCR:                   {id: ocr.Mistral},
	wire.Search:                {id: search.Perplexity},
	wire.InputTokens:           {id: "openai-input-tokens"},
	wire.AnthropicCount:        {id: "anthropic-count-tokens"},
	wire.GeminiCount:           {id: "gemini-count-tokens"},
	wire.BedrockCount:          {id: "bedrock-count-tokens"},
}

func UnaryDialect(family wire.Format) string {
	return unaryIngress[family].id
}

func ResolveUnaryDialect(surface, operation, override string) (operations.Dialect, bool) {
	if override != "" {
		codec, ok := Lookup(override)
		return codec, ok && codec.Operation.ID == operation && (surface == "native" || surface == codec.Surface)
	}
	for family, entry := range unaryIngress {
		if entry.alternative || family.Operation() != operation {
			continue
		}
		if codec, ok := Lookup(entry.id); ok && codec.Surface == surface && codec.Operation.ID == operation {
			return codec, true
		}
	}
	return operations.Dialect{}, false
}
