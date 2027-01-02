package protocols

import (
	"encoding/json"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"io"
	"math"
	"strings"
)

func Decode(encodedWire, target wire.Format, body []byte, route, encoding string) (*wire.Completion, error) {
	return decode(encodedWire, target, body, route, encoding, nil, ReasoningVisibility(target, nil), nil)
}

func DecodeRequest(encodedWire, target wire.Format, body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	return decode(encodedWire, target, body, route, encoding, request, ReasoningVisibility(target, request), nil)
}

func decode(encodedWire, target wire.Format, body []byte, route, encoding string, request *wire.Request, show bool, replay ReasoningReplay) (*wire.Completion, error) {
	if encodedWire == wire.Chat || encodedWire == wire.Responses {
		return decodeTransformed(encodedWire, target, oif.Document{}, body, route, encoding, request, show, replay)
	}
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil {
		return nil, protocolError(err.Error())
	}
	result, err := contracts.Result(wire.Descriptor(encodedWire, false), doc, oif.Complete)
	if err != nil {
		return nil, protocolError("unregistered result contract")
	}
	c, err := decodeTransformed(encodedWire, target, doc, result.Source().Bytes(), route, encoding, request, show, replay)
	if c != nil {
		c.Native = result
		if encodedWire == wire.Bedrock && target == encodedWire {
			c.SetDocument(result.Source())
		}
	}
	return c, err
}

func decodeTransformed(encodedWire, target wire.Format, doc oif.Document, body []byte, route, encoding string, request *wire.Request, show bool, replay ReasoningReplay) (*wire.Completion, error) {
	c, err := decodeWireCompletion(encodedWire, target, doc, body, route, encoding, request)
	if err != nil {
		return c, err
	}
	if !doc.Valid() && c.Native.Source().Valid() {
		doc = c.Native.Source()
	}
	return projectDecodedCompletion(encodedWire, target, doc, body, route, c, request, show, replay)
}

func projectDecodedCompletion(encodedWire, target wire.Format, doc oif.Document, body []byte, route string, c *wire.Completion, caller *wire.Request, show bool, replay ReasoningReplay) (*wire.Completion, error) {
	if encodedWire == wire.Chat && target == wire.Completions {
		body, err := projectChatCompletion(c.Body, false)
		c.SetBody(body)
		return c, err
	}
	if encodedWire != target && target.Operation() == "generation" {
		if err := validateTranslatedToolCalls(c); err != nil {
			return c, err
		}
		if supportsCandidates(encodedWire) && (!doc.Valid() || hasMultipleCandidates(encodedWire, doc.Root())) {
			translated, e := translateCandidates(encodedWire, target, doc, route, show, c, replay)
			if e != nil {
				return c, e
			}
			if translated != nil {
				c.SetBody(translated)
				return c, nil
			}
		}
		root := doc.Root()
		observeTransformations(root, replay)
		if supportsCandidates(encodedWire) {
			root = wire.Field(root, candidateField(encodedWire)).Elem(0)
		}
		projectTurn(c, encodedWire, target, root, replay, show)
		c.SetBody(renderCompletion(c, target, route, show, caller))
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
		if !doc.Valid() {
			parsed, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				return nil, protocolError("message is not an object")
			}
			doc = parsed
		}
		return decodeAnthropicDoc(doc, route, target)
	case wire.Gemini:
		if !doc.Valid() {
			parsed, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
			if err != nil {
				return nil, protocolError("generation is not an object")
			}
			doc = parsed
		}
		return decodeGeminiDoc(doc, route, target, false)
	case wire.InputTokens, wire.AnthropicCount, wire.GeminiCount, wire.BedrockCount:
		return decodeCountResult(encodedWire, target, body)
	case wire.Embeddings:
		return decodeEmbeddings(body, route, encoding, request)
	case wire.GeminiEmbeddings:
		return decodeGeminiEmbedding(body, route, encoding, request)
	case wire.GeminiEmbeddingsBatch:
		return decodeGeminiEmbeddingBatch(body, route, encoding, request)
	case wire.VertexEmbeddings:
		return decodeVertexEmbeddings(body, route, encoding, request)
	case wire.BedrockEmbeddings:
		return decodeBedrockEmbedding(body, route, encoding, request)
	case wire.Rerank:
		return decodeRerank(body, route, request)
	case wire.BedrockRerank:
		return decodeBedrockRerank(body, route, request)
	case wire.Moderation:
		return decodeModerationResult(body, route, request)
	case wire.Bedrock:
		if doc.Valid() {
			return decodeBedrockDoc(doc, route)
		}
		parsed, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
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
	if target != wire.Responses && target.Operation() == "generation" {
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
	var out []byte
	if encodedWire == target {
		out = raw(f)
	} else {
		out = countResultBody(target, n)
	}
	return &wire.Completion{Body: out, FinishReason: "stop", Usage: &wire.Usage{InputTokens: n, TotalTokens: n}}, nil
}

func countResultBody(target wire.Format, tokens int64) []byte {
	switch target {
	case wire.AnthropicCount:
		return raw(struct {
			InputTokens int64 `json:"input_tokens"`
		}{InputTokens: tokens})
	case wire.GeminiCount:
		return raw(struct {
			TotalTokens int64 `json:"totalTokens"`
		}{TotalTokens: tokens})
	default:
		return raw(struct {
			InputTokens int64  `json:"input_tokens"`
			Object      string `json:"object"`
		}{InputTokens: tokens, Object: "response.input_tokens"})
	}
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

func count(v json.RawMessage) (int64, bool) {
	if !present(v) {
		return 0, false
	}
	return wire.ParseCount(strings.TrimSpace(string(v)))
}

func GeminiUsage(raw json.RawMessage) (*wire.Usage, error) {
	if !present(raw) {
		return nil, nil
	}
	doc, err := oif.ParseJSON(raw, oif.Limits{MaxBytes: len(raw), AllowDuplicateKeys: true})
	if err != nil {
		return nil, protocolError("expected response object")
	}
	return geminiUsageValue(doc.Root())
}

func addGeminiToolInput(u *wire.Usage, tokens int64, reportedTotal bool) error {
	if tokens > math.MaxInt64-u.InputTokens-u.OutputTokens {
		return protocolError("usage count overflow")
	}
	u.InputTokens += tokens
	if !reportedTotal {
		u.TotalTokens += tokens
	}
	return nil
}

var anthropicServerToolKeys = [...]struct {
	key  string
	name string
}{
	{"web_search_requests", "web_search"},
	{"web_fetch_requests", "web_fetch"},
}

type ResponseCodec struct {
	native        *wire.Request
	caller        *wire.Request
	route         string
	encoding      string
	candidates    int64
	showReasoning bool
	replay        ReasoningReplay
	keepalive     func()
}

func PrepareResponse(native, caller *wire.Request, route, encoding string) ResponseCodec {
	candidates, path := int64(0), ""
	switch native.Family {
	case wire.Gemini:
		candidates, path = 1, "/generationConfig/candidateCount"
	case wire.Chat, wire.Completions:
		path = "/n"
	}
	if value, ok := native.OIF().Document().Lookup(path); path != "" && ok {
		if count, valid := count(value.Bytes()); valid && count > 0 {
			candidates = count
		}
	}
	return ResponseCodec{native: native, caller: caller, route: route, encoding: encoding, candidates: candidates, showReasoning: ReasoningVisibility(caller.Family, caller)}
}

func (c ResponseCodec) WithReplay(replay ReasoningReplay) ResponseCodec {
	result := c
	result.replay = replay
	return result
}

func (c ResponseCodec) Native(body []byte) (*wire.Completion, error) {
	return c.decode(body, c.native.Family)
}

func (c ResponseCodec) Project(body []byte) (*wire.Completion, error) {
	return c.decode(body, c.caller.Family)
}

func (c ResponseCodec) ProjectDecoded(body []byte, native *wire.Completion) (*wire.Completion, error) {
	if native == nil {
		return c.Project(body)
	}
	if c.native.Family == c.caller.Family {
		return native, nil
	}
	if c.native.Family == wire.Chat && c.caller.Family == wire.Completions {
		return c.Project(body)
	}
	if native.Native.Outcome() == oif.Pending {
		return c.Project(body)
	}
	op := c.caller.Family.Operation()
	if c.native.Family.Operation() == op {
		switch op {
		case "embeddings", "rerank":
			out := *native
			out.Document = oif.Document{}
			return &out, nil
		case "token_count":
			if native.Usage != nil {
				out := *native
				out.SetBody(countResultBody(c.caller.Family, native.Usage.InputTokens))
				return &out, nil
			}
		}
	}
	if op == "generation" && native.Native.Source().Valid() {
		if c.native.Family == wire.Responses && c.caller.Family != wire.Responses {
			if err := validateResponsesOutputValue(native.Native.Source().Root()); err != nil {
				return nil, err
			}
		}
		out := *native
		return projectDecodedCompletion(c.native.Family, c.caller.Family, native.Native.Source(), body, c.route, &out, c.caller, c.showReasoning, c.replay)
	}
	return c.Project(body)
}

func (c ResponseCodec) decode(body []byte, target wire.Format) (*wire.Completion, error) {
	request := c.native
	if target == wire.Responses && c.caller.Family == target {
		request = c.caller
	}
	if c.caller.Family == wire.Rerank && c.caller.Field("return_documents") != nil {
		withProjection, err := request.WithField("return_documents", raw(rerankReturnDocuments(c.caller)))
		if err != nil {
			return nil, err
		}
		request = withProjection
	}
	return decode(c.native.Family, target, body, c.route, c.encoding, request, c.showReasoning, c.replay)
}

// WithKeepalive reports provider keepalives that have no frame in the caller's
// dialect, so a translated stream still shows that the provider is alive.
func (c ResponseCodec) WithKeepalive(keepalive func()) ResponseCodec {
	c.keepalive = keepalive
	return c
}

func (c ResponseCodec) Stream(reader io.Reader, maxEvent int, emit wire.Emit, observe func(oif.Event) error) (*wire.Completion, error) {
	return streamWithEventsReasoning(c.native.Family, c.caller.Family, reader, maxEvent, c.route, c.caller.IncludeUsage, emit, observe, streamProjection{caller: c.caller, visible: c.showReasoning, replay: c.replay, keepalive: c.keepalive}, c.candidates)
}

func (c ResponseCodec) StreamNative(reader io.Reader, maxEvent int, emit wire.Emit, observe func(oif.Event) error) (*wire.Completion, error) {
	return StreamWithEvents(c.native.Family, c.native.Family, reader, maxEvent, c.route, true, emit, observe, c.candidates)
}

func (c ResponseCodec) Aggregate(reader io.Reader, maxEvent int, observe func(oif.Event) error) (*wire.Completion, error) {
	return streamWithEventsReasoning(c.native.Family, c.caller.Family, reader, maxEvent, c.route, c.caller.IncludeUsage, func([]byte) error { return nil }, observe, streamProjection{caller: c.caller, visible: c.showReasoning, replay: c.replay, aggregate: true}, c.candidates)
}
