package protocols

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"

	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func embeddingDimensions(request *wire.Request, index int) (int64, bool) {
	if request == nil {
		return 0, false
	}
	root := request.OIF().Document().Root()
	switch request.Family {
	case wire.GeminiEmbeddings:
		return wire.FieldCount(root, "outputDimensionality")
	case wire.GeminiEmbeddingsBatch:
		return wire.FieldCount(wire.Field(root, "requests").Elem(index), "outputDimensionality")
	case wire.VertexEmbeddings:
		return wire.FieldCount(wire.Field(root, "parameters"), "outputDimensionality")
	case wire.Embeddings:
		if n, ok := wire.FieldCount(root, "output_dimension"); ok {
			return n, true
		}
	}
	return wire.FieldCount(root, "dimensions")
}

type embeddingsUsageBody struct {
	PromptTokens int64 `json:"prompt_tokens"`
	TotalTokens  int64 `json:"total_tokens"`
}

type embeddingItemFloat struct {
	Embedding []float64 `json:"embedding"`
	Index     int       `json:"index"`
	Object    string    `json:"object"`
}

type embeddingItemBase64 struct {
	Embedding string `json:"embedding"`
	Index     int    `json:"index"`
	Object    string `json:"object"`
}

type embeddingsResponseBody struct {
	Data   any                  `json:"data"`
	Model  string               `json:"model"`
	Object string               `json:"object"`
	Usage  *embeddingsUsageBody `json:"usage,omitempty"`
}

var embeddingObjectJSON = json.RawMessage(`"embedding"`)

func encodeBase64Embedding(values []float64) (string, error) {
	buf := make([]byte, 4*len(values))
	for i, value := range values {
		converted := float32(value)
		if math.IsInf(float64(converted), 0) {
			return "", protocolError("embedding exceeds float32 range")
		}
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(converted))
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

func validateFloatEmbedding(vector []float64, request *wire.Request, index int) error {
	if len(vector) == 0 {
		return protocolError("invalid embedding vector")
	}
	if want, known := embeddingDimensions(request, index); known && int64(len(vector)) != want {
		return protocolError("embedding dimensions do not match request")
	}
	for _, value := range vector {
		if math.IsInf(value, 0) || math.IsNaN(value) {
			return protocolError("non-finite embedding")
		}
	}
	return nil
}

func embeddingItems(data []json.RawMessage, encoding string, request *wire.Request) ([]json.RawMessage, error) {
	seen := make([]bool, len(data))
	for i, v := range data {
		item, e := object(v)
		if e != nil {
			return nil, protocolError("invalid embedding")
		}
		index, ok := count(item["index"])
		if !ok || index >= int64(len(data)) || seen[index] {
			return nil, protocolError("invalid embedding index")
		}
		seen[index] = true
		var values []float64
		var fromBase64 bool
		rawEmbedding := bytes.TrimSpace(item["embedding"])
		if len(rawEmbedding) > 0 && rawEmbedding[0] == '"' {
			var encoded string
			if json.Unmarshal(rawEmbedding, &encoded) == nil {
				fromBase64 = true
				b, e := base64.StdEncoding.DecodeString(encoded)
				if e != nil || len(b) == 0 || len(b)%4 != 0 {
					return nil, protocolError("invalid base64 embedding")
				}
				values = make([]float64, 0, len(b)/4)
				for pos := 0; pos < len(b); pos += 4 {
					v := math.Float32frombits(binary.LittleEndian.Uint32(b[pos:]))
					if math.IsInf(float64(v), 0) || math.IsNaN(float64(v)) {
						return nil, protocolError("non-finite embedding")
					}
					values = append(values, float64(v))
				}
			}
		}
		if !fromBase64 {
			var err error
			values, err = floatVector(rawEmbedding)
			if err != nil {
				return nil, err
			}
		}
		if want, known := embeddingDimensions(request, int(index)); known && int64(len(values)) != want {
			return nil, protocolError("embedding dimensions do not match request")
		}
		for _, value := range values {
			if math.IsInf(value, 0) || math.IsNaN(value) {
				return nil, protocolError("non-finite embedding")
			}
		}
		if encoding == "float" && fromBase64 {
			item["embedding"] = raw(values)
		}
		if encoding == "base64" && !fromBase64 {
			encoded, err := encodeBase64Embedding(values)
			if err != nil {
				return nil, err
			}
			item["embedding"] = raw(encoded)
		}
		item["object"] = embeddingObjectJSON
		data[i] = raw(item)
	}
	return data, nil
}

func nativeEmbeddingsCompletion(values [][]float64, route, encoding string, usage *wire.Usage, request *wire.Request) (*wire.Completion, error) {
	var data any
	if encoding == "base64" {
		items := make([]embeddingItemBase64, len(values))
		for i, vector := range values {
			if err := validateFloatEmbedding(vector, request, i); err != nil {
				return nil, err
			}
			encoded, err := encodeBase64Embedding(vector)
			if err != nil {
				return nil, err
			}
			items[i] = embeddingItemBase64{
				Embedding: encoded,
				Index:     i,
				Object:    "embedding",
			}
		}
		data = items
	} else {
		items := make([]embeddingItemFloat, len(values))
		for i, vector := range values {
			if err := validateFloatEmbedding(vector, request, i); err != nil {
				return nil, err
			}
			items[i] = embeddingItemFloat{
				Embedding: vector,
				Index:     i,
				Object:    "embedding",
			}
		}
		data = items
	}
	resp := embeddingsResponseBody{
		Data:   data,
		Model:  route,
		Object: "list",
	}
	if usage != nil {
		resp.Usage = &embeddingsUsageBody{
			PromptTokens: usage.InputTokens,
			TotalTokens:  usage.TotalTokens,
		}
	}
	body, err := json.Marshal(resp)
	if err != nil {
		return nil, protocolError("invalid embeddings result")
	}
	return &wire.Completion{Body: body, FinishReason: "stop", Usage: usage}, nil
}

func floatVector(raw json.RawMessage) ([]float64, error) {
	if len(raw) == 0 || bytes.IndexByte(raw, 'n') >= 0 {
		return nil, protocolError("invalid embedding vector")
	}
	var values []float64
	if err := json.Unmarshal(raw, &values); err != nil || len(values) == 0 {
		return nil, protocolError("invalid embedding vector")
	}
	return values, nil
}

func validateEmbeddingCount(request *wire.Request, actual int) error {
	if request == nil {
		return nil
	}
	var expected int
	switch request.Family {
	case wire.Embeddings:
		count, ok := embeddingInputCount(request.Field("input"))
		if !ok {
			return nil
		}
		expected = count
	case wire.GeminiEmbeddingsBatch:
		if len(request.Field("requests")) == 0 {
			return nil
		}
		expected = len(arr(request.Field("requests")))
	case wire.VertexEmbeddings:
		if len(request.Field("instances")) == 0 {
			return nil
		}
		expected = len(arr(request.Field("instances")))
	case wire.GeminiEmbeddings, wire.BedrockEmbeddings:
		expected = 1
	default:
		return nil
	}
	if expected != actual {
		return protocolError("embedding count does not match input count")
	}
	return nil
}

func geminiEmbeddingsObject(body []byte) (Object, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid embeddings result")
	}
	if !present(f["error"]) {
		return f, nil
	}
	if upstream := openai.ParseErrorBody(body); upstream != nil {
		return nil, upstream
	}
	return nil, protocolError("invalid native error envelope")
}

func decodeGeminiEmbedding(body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	f, e := geminiEmbeddingsObject(body)
	if e != nil {
		return nil, e
	}
	embedding, e := optionalObject(f["embedding"])
	if e != nil {
		return nil, e
	}
	values, err := floatVector(embedding["values"])
	if err != nil {
		return nil, err
	}
	usage, err := geminiEmbeddingUsage(f)
	if err != nil {
		return nil, err
	}
	return nativeEmbeddingsCompletion([][]float64{values}, route, encoding, usage, request)
}

// geminiEmbeddingUsage is the usage a Gemini embedding response reports in its
// usageMetadata: the tokens of the prompt. A response that reports none has no
// usage.
func geminiEmbeddingUsage(f Object) (*wire.Usage, error) {
	metadata, e := optionalObject(f["usageMetadata"])
	if e != nil {
		return nil, e
	}
	if !present(metadata["promptTokenCount"]) {
		return nil, nil
	}
	n, ok := count(metadata["promptTokenCount"])
	if !ok {
		return nil, protocolError("invalid embeddings usage")
	}
	return &wire.Usage{InputTokens: n, TotalTokens: n}, nil
}

func decodeGeminiEmbeddingBatch(body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	f, e := geminiEmbeddingsObject(body)
	if e != nil {
		return nil, e
	}
	embeddings := arr(f["embeddings"])
	if len(embeddings) == 0 {
		return nil, protocolError("missing embeddings")
	}
	if err := validateEmbeddingCount(request, len(embeddings)); err != nil {
		return nil, err
	}
	values := make([][]float64, len(embeddings))
	for i, v := range embeddings {
		item, e := object(v)
		if e != nil {
			return nil, protocolError("invalid embedding")
		}
		vector, err := floatVector(item["values"])
		if err != nil {
			return nil, err
		}
		values[i] = vector
	}
	usage, err := geminiEmbeddingUsage(f)
	if err != nil {
		return nil, err
	}
	return nativeEmbeddingsCompletion(values, route, encoding, usage, request)
}

func decodeVertexEmbeddings(body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	f, e := geminiEmbeddingsObject(body)
	if e != nil {
		return nil, e
	}
	predictions := arr(f["predictions"])
	if len(predictions) == 0 {
		return nil, protocolError("missing embeddings")
	}
	if err := validateEmbeddingCount(request, len(predictions)); err != nil {
		return nil, err
	}
	values := make([][]float64, len(predictions))
	var tokens int64
	var counted int
	for i, v := range predictions {
		prediction, e := object(v)
		if e != nil {
			return nil, protocolError("invalid embedding")
		}
		embedding, e := optionalObject(prediction["embeddings"])
		if e != nil {
			return nil, e
		}
		vector, err := floatVector(embedding["values"])
		if err != nil {
			return nil, err
		}
		values[i] = vector
		if statistics, e := optionalObject(embedding["statistics"]); e != nil {
			return nil, e
		} else if present(statistics["token_count"]) {
			n, ok := count(statistics["token_count"])
			if !ok || n > math.MaxInt64-tokens {
				return nil, protocolError("invalid embeddings usage")
			}
			tokens += n
			counted++
		}
	}
	var usage *wire.Usage
	if counted == len(predictions) {
		usage = &wire.Usage{InputTokens: tokens, TotalTokens: tokens}
	}
	return nativeEmbeddingsCompletion(values, route, encoding, usage, request)
}

func decodeBedrockEmbedding(body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid embeddings result")
	}
	if present(f["message"]) && !present(f["embedding"]) {
		if upstream := openai.ParseErrorBody(body); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	values, err := floatVector(f["embedding"])
	if err != nil {
		return nil, err
	}
	n, ok := count(f["inputTextTokenCount"])
	if !ok {
		return nil, protocolError("invalid embeddings usage")
	}
	usage := &wire.Usage{InputTokens: n, TotalTokens: n}
	return nativeEmbeddingsCompletion([][]float64{values}, route, encoding, usage, request)
}

func decodeEmbeddings(body []byte, route, encoding string, request *wire.Request) (*wire.Completion, error) {
	f, e := object(body)
	if e != nil {
		return nil, protocolError("invalid embeddings result")
	}
	data := arr(f["data"])
	if len(data) == 0 {
		return nil, protocolError("missing embeddings")
	}
	if err := validateEmbeddingCount(request, len(data)); err != nil {
		return nil, err
	}
	data, err := embeddingItems(data, encoding, request)
	if err != nil {
		return nil, err
	}
	f["data"] = raw(data)
	f["model"] = raw(route)
	f["object"] = raw("list")
	c := &wire.Completion{Body: raw(f), FinishReason: "stop"}
	usage, e := optionalObject(f["usage"])
	if e != nil {
		return nil, e
	}
	if usage != nil {
		prompt, hasPrompt := count(usage["prompt_tokens"])
		total, hasTotal := count(usage["total_tokens"])
		if !hasPrompt && !hasTotal || hasPrompt && hasTotal && total < prompt {
			return nil, protocolError("invalid embeddings usage")
		}
		if !hasPrompt {
			prompt = total
		}
		c.Usage = &wire.Usage{InputTokens: prompt, TotalTokens: max(prompt, total)}
	}
	return c, nil
}
