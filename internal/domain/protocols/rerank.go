package protocols

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

// encodeRerank conforms a rerank request to the vendor's reviewed rerank
// shape. Rerank has no common wire, so a vendor without one is refused.
func encodeRerank(vendor string, f Object) ([]byte, error) {
	delete(f, "stream")
	if docs := arr(f["documents"]); len(docs) > 0 && present(f["top_n"]) {
		if topN, ok := count(f["top_n"]); ok && topN > int64(len(docs)) {
			f["top_n"] = raw(len(docs))
		}
	}
	if _, shape, reviewed := vendors.Shape(vendor, "rerank"); reviewed {
		conform(shape, f)
	}
	return json.Marshal(f)
}

func rerankLimit(r *wire.Request) (int64, bool) {
	if r == nil {
		return 0, false
	}
	doc := r.OIF().Document()
	if r.Family == wire.BedrockRerank {
		limit, _ := doc.Lookup("/rerankingConfiguration/bedrockRerankingConfiguration/numberOfResults")
		return wire.Count(limit)
	}
	if n, ok := wire.FieldCount(doc.Root(), "top_n"); ok {
		return n, true
	}
	return wire.FieldCount(doc.Root(), "top_k")
}

func rerankDocumentTexts(r *wire.Request) []string {
	if r == nil {
		return nil
	}
	if r.Family == wire.BedrockRerank {
		sources, _ := r.OIF().Document().Lookup("/sources")
		documents := make([]string, 0, len(sources.Elements()))
		for _, source := range sources.Elements() {
			inline, _ := source.Lookup("inlineDocumentSource")
			document, _ := inline.Lookup("textDocument")
			text, _ := document.Lookup("text")
			value, _ := text.Text()
			documents = append(documents, value)
		}
		return documents
	}
	documents, _ := r.OIF().Document().Lookup("/documents")
	texts := make([]string, documents.Len())
	for i, document := range documents.Elements() {
		if document.Kind() == oif.Object {
			texts[i] = chars(member(document, "text"))
		} else {
			texts[i] = chars(document)
		}
	}
	return texts
}

func rerankReturnDocuments(r *wire.Request) bool {
	if r == nil {
		return false
	}
	var want bool
	_ = json.Unmarshal(r.Field("return_documents"), &want)
	return want
}

func decodeRerank(body []byte, route string, request *wire.Request) (*wire.Completion, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid rerank result")
	}
	texts := rerankDocumentTexts(request)
	c := &wire.Completion{FinishReason: "stop"}
	out := Object{"object": raw("list"), "model": raw(route)}
	if present(f["results"]) {
		results, err := rerankResults(arr(f["results"]), "relevance_score", true, request, texts)
		if err != nil {
			return nil, err
		}
		out["results"] = raw(results)
		if id, ok := f["id"]; ok && present(id) {
			if str(id) == "" {
				return nil, protocolError("invalid rerank id")
			}
			out["id"] = id
			c.UpstreamID = str(id)
		}
		if present(f["meta"]) {
			meta, e := optionalObject(f["meta"])
			if e != nil {
				return nil, e
			}
			if billed, e := optionalObject(meta["billed_units"]); e != nil {
				return nil, e
			} else if units, ok := decimalField(billed["search_units"]); ok {
				c.Usage = &wire.Usage{MediaUnits: &units}
			} else if present(billed["search_units"]) {
				return nil, protocolError("invalid rerank usage")
			}
		}
		// Token-billed rerankers, such as Jina's, Together's and Infinity's,
		// report usage beside their results.
		if c.Usage == nil && present(f["usage"]) {
			usage, err := rerankTokenUsage(f["usage"])
			if err != nil {
				return nil, err
			}
			if usage != nil {
				c.Usage = usage
				out["usage"] = raw(Object{"total_tokens": raw(usage.TotalTokens)})
			}
		}
	} else if present(f["data"]) {
		results, err := rerankResults(arr(f["data"]), "relevance_score", true, request, texts)
		if err != nil {
			return nil, err
		}
		out["results"] = raw(results)
		if present(f["usage"]) {
			usage, err := rerankTokenUsage(f["usage"])
			if err != nil {
				return nil, err
			}
			if usage != nil {
				c.Usage = usage
				out["usage"] = raw(Object{"total_tokens": raw(usage.TotalTokens)})
			}
		}
	} else {
		return nil, protocolError("missing rerank results")
	}
	c.Body = raw(out)
	return c, nil
}

// rerankTokenUsage reads the tokens a reranker reports reading.
func rerankTokenUsage(raw json.RawMessage) (*wire.Usage, error) {
	usage, err := optionalObject(raw)
	if err != nil {
		return nil, err
	}
	if !present(usage["total_tokens"]) {
		return nil, nil
	}
	n, ok := count(usage["total_tokens"])
	if !ok {
		return nil, protocolError("invalid rerank usage")
	}
	return &wire.Usage{InputTokens: n, TotalTokens: n}, nil
}

func rerankResults(items []json.RawMessage, scoreField string, verifyEcho bool, request *wire.Request, texts []string) ([]Object, error) {
	if len(items) == 0 {
		return nil, protocolError("missing rerank results")
	}
	if limit, ok := rerankLimit(request); ok && int64(len(items)) > limit {
		return nil, protocolError("rerank results exceed requested count")
	}
	wantDocuments := rerankReturnDocuments(request)
	seen := map[int64]bool{}
	results := make([]Object, 0, len(items))
	for _, v := range items {
		item, e := object(v)
		if e != nil {
			return nil, protocolError("invalid rerank result")
		}
		index, ok := count(item["index"])
		if !ok || seen[index] || request != nil && index >= int64(len(texts)) {
			return nil, protocolError("invalid rerank index")
		}
		seen[index] = true
		var score float64
		if err := json.Unmarshal(item[scoreField], &score); err != nil || !present(item[scoreField]) || math.IsNaN(score) || math.IsInf(score, 0) {
			return nil, protocolError("invalid rerank relevance score")
		}
		entry := Object{"index": raw(index), "relevance_score": raw(score)}
		if wantDocuments && verifyEcho && present(item["document"]) {
			var document string
			if err := json.Unmarshal(item["document"], &document); err != nil {
				var echoed struct {
					Text *string `json:"text"`
				}
				if json.Unmarshal(item["document"], &echoed) == nil && echoed.Text != nil {
					document = *echoed.Text
				} else if index < int64(len(texts)) {
					document = texts[index]
				}
			}
			entry["document"] = raw(document)
		} else if wantDocuments && index < int64(len(texts)) {
			entry["document"] = raw(texts[index])
		}
		results = append(results, entry)
	}
	return results, nil
}

func decimalField(raw json.RawMessage) (string, bool) {
	if !present(raw) {
		return "", false
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		value, err := strconv.ParseFloat(number.String(), 64)
		if err == nil && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			return number.String(), true
		}
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		value, err := strconv.ParseFloat(text, 64)
		if err == nil && !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			return text, true
		}
	}
	return "", false
}
