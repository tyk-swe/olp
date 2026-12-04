package protocols

import (
	"encoding/json"
	"math"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func Decode(encodedWire, target wire.Format, body []byte, route, encoding string) (*wire.Completion, error) {
	return decode(encodedWire, target, body, route, encoding, nil, ReasoningVisibility(target, nil))
}

func DecodeRequest(encodedWire, target wire.Format, body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	return decode(encodedWire, target, body, route, encoding, request, ReasoningVisibility(target, request))
}

func decode(encodedWire, target wire.Format, body []byte, route, encoding string, request *wire.Request, show bool) (*wire.Completion, error) {
	if encodedWire == wire.Chat || encodedWire == wire.Responses {
		return decodeTransformed(encodedWire, target, oif.Document{}, body, route, encoding, request, show)
	}
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return nil, protocolError(err.Error())
	}
	result, err := contracts.Result(wire.Descriptor(encodedWire, false), doc, oif.Complete)
	if err != nil {
		return nil, protocolError("unregistered result contract")
	}
	c, err := decodeTransformed(encodedWire, target, doc, result.Source().Bytes(), route, encoding, request, show)
	if c != nil {
		c.Native = result
		if encodedWire == wire.Bedrock && target == encodedWire {
			c.Body = result.Source().Bytes()
		}
	}
	return c, err
}

func decodeTransformed(encodedWire, target wire.Format, doc oif.Document, body []byte, route, encoding string, request *wire.Request, show bool) (*wire.Completion, error) {
	c, err := decodeWireCompletion(encodedWire, target, doc, body, route, encoding, request)
	if err != nil {
		return c, err
	}
	if !doc.Valid() && c.Native.Source().Valid() {
		doc = c.Native.Source()
	}
	return projectDecodedCompletion(encodedWire, target, doc, body, route, c, show)
}

func projectDecodedCompletion(encodedWire, target wire.Format, doc oif.Document, body []byte, route string, c *wire.Completion, show bool) (*wire.Completion, error) {
	if encodedWire == wire.Chat && target == wire.Completions {
		var err error
		c.Body, err = projectChatCompletion(c.Body, false)
		return c, err
	}
	if encodedWire != target && target.Operation() == "generation" {
		for _, call := range c.ToolCalls {
			if call.ID == "" || call.Name == "" {
				return c, protocolError("incomplete translated tool identity")
			}
			if _, err := object([]byte(call.Arguments)); err != nil {
				return c, protocolError("translated tool arguments must be a JSON object")
			}
		}
		if supportsCandidates(encodedWire) && (!doc.Valid() || hasMultipleCandidates(encodedWire, doc.Root())) {
			translated, e := translateCandidates(encodedWire, target, body, route, show)
			if e != nil {
				return c, e
			}
			if translated != nil {
				c.Body = translated
				return c, nil
			}
		}
		c.Body = renderCompletion(c, target, route, show)
	}
	return c, nil
}

func decodeWireCompletion(encodedWire, target wire.Format, doc oif.Document, body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	switch encodedWire {
	case wire.Completions:
		return openai.DecodeCompletions(body, route)
	case wire.Chat, wire.MistralFIM:
		return openai.DecodeChat(body, route, target)
	case wire.Responses:
		return decodeResponsesWire(target, body, route, request)
	case wire.CohereChat:
		return decodeCohereChat(body)
	case wire.Anthropic:
		if doc.Valid() {
			return decodeAnthropicDoc(doc, route, target)
		}
		return decodeAnthropic(body, route)
	case wire.Gemini:
		if doc.Valid() {
			return decodeGeminiDoc(doc, route, target, false)
		}
		return decodeGemini(body, route, false)
	case wire.InputTokens, wire.AnthropicCount, wire.GeminiCount, wire.BedrockCount:
		return decodeCountResult(encodedWire, target, body)
	case wire.Embeddings:
		return decodeEmbeddings(body, route, encoding, request)
	case wire.GeminiEmbeddings:
		return decodeGeminiEmbedding(body, route, encoding)
	case wire.GeminiEmbeddingsBatch:
		return decodeGeminiEmbeddingBatch(body, route, encoding, request)
	case wire.VertexEmbeddings:
		return decodeVertexEmbeddings(body, route, encoding, request)
	case wire.BedrockEmbeddings:
		return decodeBedrockEmbedding(body, route, encoding)
	case wire.Rerank:
		return decodeRerank(body, route, request)
	case wire.BedrockRerank:
		return decodeBedrockRerank(body, route, request)
	case wire.Moderation:
		return decodeModerationResult(body, route, request)
	case "bedrock":
		if doc.Valid() {
			return decodeBedrockDoc(doc, route)
		}
		parsed, err := oif.ParseJSON(body, oif.Limits{})
		if err != nil {
			return nil, protocolError("invalid Converse result")
		}
		return decodeBedrockDoc(parsed, route)
	default:
		return nil, protocolError("unknown response family")
	}
}

func decodeResponsesWire(target wire.Format, body []byte, route string, request *wire.Request) (*wire.Completion, error) {
	var background bool
	if request != nil && target == wire.Responses {
		_ = json.Unmarshal(request.Field("background"), &background)
	}
	var c *wire.Completion
	var err error
	if background {
		c, err = openai.DecodeBackgroundResponse(body, route)
	} else {
		c, err = openai.DecodeResponse(body, route)
	}
	if err != nil {
		return nil, err
	}
	if target == wire.Anthropic || target == wire.Chat {
		if err := validateResponsesOutputValue(c.Native.Source().Root()); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func decodeCountResult(encodedWire, target wire.Format, body []byte) (*wire.Completion, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid count result")
	}
	key := "input_tokens"
	if encodedWire == wire.GeminiCount {
		key = "totalTokens"
	}
	if encodedWire == wire.BedrockCount {
		key = "inputTokens"
	}
	n, ok := count(f[key])
	if !ok {
		return nil, protocolError("missing token count")
	}
	out := Object{"input_tokens": raw(n), "object": raw("response.input_tokens")}
	if target == wire.AnthropicCount {
		out = Object{"input_tokens": raw(n)}
	}
	if target == wire.GeminiCount {
		out = Object{"totalTokens": raw(n)}
	}
	if encodedWire == target {
		out = f
	}
	return &wire.Completion{Body: raw(out), FinishReason: "stop", Usage: &wire.Usage{InputTokens: n, TotalTokens: n}}, nil
}

func decodeModerationResult(body []byte, route string, request *wire.Request) (*wire.Completion, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid moderation result")
	}
	if len(arr(f["results"])) == 0 {
		return nil, protocolError("missing moderation results")
	}
	if err := validateModerationCount(request, len(arr(f["results"]))); err != nil {
		return nil, err
	}
	for _, v := range arr(f["results"]) {
		r, e := object(v)
		if e != nil {
			return nil, protocolError("invalid moderation result")
		}
		var flagged bool
		if !present(r["flagged"]) || json.Unmarshal(r["flagged"], &flagged) != nil {
			return nil, protocolError("missing moderation decision")
		}
		categories, e := object(r["categories"])
		if e != nil || len(categories) == 0 {
			return nil, protocolError("missing moderation categories")
		}
		for _, v := range categories {
			var decision bool
			if !present(v) || json.Unmarshal(v, &decision) != nil {
				return nil, protocolError("invalid moderation category")
			}
		}
		scores, e := object(r["category_scores"])
		if e != nil || len(scores) != len(categories) {
			return nil, protocolError("missing moderation scores")
		}
		for category := range categories {
			v := scores[category]
			var score float64
			if !present(v) || json.Unmarshal(v, &score) != nil || math.IsInf(score, 0) || math.IsNaN(score) {
				return nil, protocolError("invalid moderation score")
			}
		}
	}
	if _, ok := f["model"]; ok {
		f["model"] = raw(route)
	}
	return &wire.Completion{Body: raw(f), FinishReason: "stop"}, nil
}

func decodeAnthropic(body []byte, route string) (*wire.Completion, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return nil, protocolError("message is not an object")
	}
	return decodeAnthropicDoc(doc, route, wire.Anthropic)
}

func optionalObject(v json.RawMessage) (Object, error) {
	if !present(v) {
		return nil, nil
	}
	f, e := object(v)
	if e != nil {
		return nil, protocolError("expected response object")
	}
	return f, nil
}

func anthropicFinish(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}

func decodeGemini(body []byte, route string, partial bool) (*wire.Completion, error) {
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return nil, protocolError("generation is not an object")
	}
	return decodeGeminiDoc(doc, route, wire.Gemini, partial)
}

func validateModerationCount(request *wire.Request, actual int) error {
	if request == nil || request.Family != wire.Moderation {
		return nil
	}
	input, exists := request.OIF().Document().Root().Lookup("input")
	if !exists {
		return nil
	}
	if actual != moderationResultCount(input) {
		return protocolError("moderation count does not match input scope")
	}
	return nil
}

func moderationResultCount(input oif.Value) int {
	if items := input.Elements(); input.Kind() == oif.Array && len(items) > 0 && items[0].Kind() == oif.String {
		return len(items)
	}
	return 1
}
