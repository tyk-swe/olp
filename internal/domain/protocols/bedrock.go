package protocols

import (
	"bytes"
	"encoding/json"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"regexp"
	"strconv"
)

// AWS Bedrock Converse ToolName contract across ToolSpecification.name,
// SpecificToolChoice.name, and ToolUseBlock.name:
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ContentBlock.html (checked 2026-12-02)
var bedrockToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func validateBedrockToolName(name string) error {
	if !bedrockToolNamePattern.MatchString(name) {
		return unsupported("tool name")
	}
	return nil
}

func encodeBedrock(c *Generation, model, operation string) (Object, error) {
	if n := c.Parameters["n"]; present(n) && !wire.IsOne(string(n)) {
		return nil, unsupported("n")
	}
	var schemaFormat Object
	if v := c.Parameters["response_format"]; present(v) {
		var e error
		if schemaFormat, e = jsonSchemaFormat(v); e != nil {
			return nil, e
		}
		if operation == "token_count" && schemaFormat != nil {
			return nil, unsupported("response_format")
		}
	}
	inference, err := encodeBedrockInference(c.Parameters)
	if err != nil {
		return nil, err
	}
	messages, system, err := encodeBedrockMessages(c.Messages)
	if err != nil {
		return nil, err
	}
	f := Object{"messages": raw(messages)}
	if len(system) > 0 {
		f["system"] = raw(system)
	}
	if schemaFormat != nil {
		var compact bytes.Buffer
		if e := json.Compact(&compact, schemaFormat["schema"]); e != nil {
			return nil, unsupported("response_format schema")
		}
		jsonSchema := Object{"schema": raw(compact.String()), "name": raw(str(schemaFormat["name"]))}
		if d := schemaFormat["description"]; present(d) {
			jsonSchema["description"] = d
		}
		f["outputConfig"] = raw(Object{"textFormat": raw(Object{"type": raw("json_schema"), "structure": raw(Object{"jsonSchema": raw(jsonSchema)})})})
	}
	if operation != "token_count" && len(inference) > 0 {
		f["inferenceConfig"] = raw(inference)
	}
	toolConfig, err := encodeBedrockToolConfig(c.Tools, c.Parameters["tool_choice"])
	if err != nil {
		return nil, err
	}
	if toolConfig != nil {
		f["toolConfig"] = raw(toolConfig)
	}
	if operation == "token_count" {
		return Object{"input": raw(Object{"converse": raw(f)})}, nil
	}
	return f, nil
}

var bedrockInferenceParams = [...]paramPair{
	{"max_output_tokens", "maxTokens"},
	{"temperature", "temperature"},
	{"top_p", "topP"},
	{"stop", "stopSequences"},
}

type (
	bedrockTextPart struct {
		Text string `json:"text"`
	}
	bedrockByteSource struct {
		Bytes string `json:"bytes"`
	}
	bedrockMedia struct {
		Format string            `json:"format"`
		Source bedrockByteSource `json:"source"`
	}
	bedrockImgPart struct {
		Image bedrockMedia `json:"image"`
	}
	bedrockToolRes struct {
		Status    string `json:"status,omitempty"`
		Content   []any  `json:"content"`
		ToolUseID string `json:"toolUseId"`
	}
	bedrockToolResPart struct {
		ToolResult bedrockToolRes `json:"toolResult"`
	}
	bedrockToolUse struct {
		Input     json.RawMessage `json:"input"`
		Name      string          `json:"name"`
		ToolUseID string          `json:"toolUseId"`
	}
	bedrockToolUsePart struct {
		ToolUse bedrockToolUse `json:"toolUse"`
	}
	bedrockMsg struct {
		Content []any  `json:"content"`
		Role    string `json:"role"`
	}
	bedrockInputSchema struct {
		JSON json.RawMessage `json:"json"`
	}
	bedrockToolSpec struct {
		Strict      *bool              `json:"strict,omitempty"`
		Description string             `json:"description,omitempty"`
		InputSchema bedrockInputSchema `json:"inputSchema"`
		Name        string             `json:"name"`
	}
	bedrockToolWrap struct {
		ToolSpec bedrockToolSpec `json:"toolSpec"`
	}
)

func encodeBedrockInference(params Object) (Object, error) {
	inference := Object{}
	for _, pair := range bedrockInferenceParams {
		if v := params[pair.canonical]; present(v) {
			if pair.canonical == "max_output_tokens" {
				n, ok := count(v)
				if !ok || n == 0 || n > 2147483647 {
					return nil, unsupported("max_output_tokens")
				}
			}
			if pair.canonical == "stop" && str(v) != "" {
				v = raw([1]string{str(v)})
			}
			inference[pair.wire] = v
		}
	}
	return inference, nil
}

func encodeBedrockMessages(input []Message) ([]bedrockMsg, []any, error) {
	type turn struct {
		role    string
		content []any
	}
	turns := make([]turn, 0, len(input))
	system := []any{}
	for i, m := range input {
		if m.Role != "tool" && m.ToolID != "" {
			return nil, nil, unsupported("tool result ID on non-tool message")
		}
		parts, err := encodeParts(m, i, wire.Bedrock)
		if err != nil {
			return nil, nil, err
		}
		if m.Role == "system" || m.Role == "developer" {
			if m.ToolID != "" || len(m.Calls) > 0 {
				return nil, nil, unsupported("system tool metadata")
			}
			system = append(system, parts...)
			continue
		}
		role := m.Role
		if role == "tool" {
			if m.ToolID == "" || len(m.Calls) > 0 {
				return nil, nil, unsupported("tool result")
			}
			if len(parts) == 0 {
				parts = []any{bedrockTextPart{Text: ""}}
			}
			result := bedrockToolRes{Content: parts, ToolUseID: m.ToolID}
			if m.ToolError {
				result.Status = "error"
			}
			parts = []any{bedrockToolResPart{ToolResult: result}}
			role = "user"
		}
		if role != "user" && role != "assistant" {
			return nil, nil, unsupported("message role")
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].content = append(turns[n-1].content, parts...)
		} else {
			turns = append(turns, turn{role, parts})
		}
	}
	messages := make([]bedrockMsg, len(turns))
	for i, t := range turns {
		if err := validateBedrockDocumentTurn(t.content); err != nil {
			return nil, nil, err
		}
		messages[i] = bedrockMsg{Content: t.content, Role: t.role}
	}
	return messages, system, nil
}

func encodeBedrockToolConfig(input []Tool, choice json.RawMessage) (Object, error) {
	if len(input) == 0 {
		if present(choice) && str(choice) != "none" && str(choice) != "auto" {
			return nil, unsupported("tool choice without tools")
		}
		return nil, nil
	}
	if present(choice) && str(choice) == "none" {
		return nil, nil
	}
	tools := make([]bedrockToolWrap, 0, len(input))
	names := make(map[string]struct{}, len(input))
	for _, t := range input {
		if err := validateBedrockToolName(t.Name); err != nil {
			return nil, err
		}
		if _, exists := names[t.Name]; exists {
			return nil, unsupported("tool name")
		}
		names[t.Name] = struct{}{}
		schema := t.Schema
		if !present(schema) {
			schema = emptyObjectSchema
		}
		if _, e := object(schema); e != nil {
			return nil, unsupported("tool schema")
		}
		tools = append(tools, bedrockToolWrap{ToolSpec: bedrockToolSpec{
			Strict:      t.Strict,
			Description: t.Description,
			InputSchema: bedrockInputSchema{JSON: schema},
			Name:        t.Name,
		}})
	}
	cfg := Object{"tools": raw(tools)}
	if present(choice) {
		switch str(choice) {
		case "auto":
			cfg["toolChoice"] = json.RawMessage(`{"auto":{}}`)
		case "required":
			cfg["toolChoice"] = json.RawMessage(`{"any":{}}`)
		default:
			ch, e := object(choice)
			if e != nil {
				return nil, e
			}
			fn, e := object(ch["function"])
			if e != nil {
				return nil, e
			}
			name := str(fn["name"])
			if err := validateBedrockToolName(name); err != nil {
				return nil, err
			}
			if _, ok := names[name]; !ok {
				return nil, unsupported("unknown named tool")
			}
			cfg["toolChoice"] = raw(struct {
				Tool struct {
					Name string `json:"name"`
				} `json:"tool"`
			}{Tool: struct {
				Name string `json:"name"`
			}{Name: name}})
		}
	}
	return cfg, nil
}

func bedrockFinish(reason string) string {
	switch reason {
	case "tool_use":
		return "tool_calls"
	case "max_tokens", "model_context_window_exceeded":
		return "length"
	case "content_filtered", "guardrail_intervened":
		return "content_filter"
	default:
		return "stop"
	}
}

// ParseBedrockRequest retains the native Converse document. Its model and
// delivery mode belong to the URL, so neither is introduced into the payload.
func ParseBedrockRequest(body []byte, model string, stream bool) (*wire.Request, error) {
	if trimmed := bytes.TrimSpace(body); len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one valid JSON object."}
	}
	doc, err := oif.ParseJSON(body, oif.Limits{AllowDuplicateKeys: true})
	if err != nil || doc.Root().Kind() != oif.Object {
		return nil, &wire.RequestError{Code: "invalid_json", Message: "The request body must be one valid JSON object."}
	}
	if !ids.ValidRouteSlug(model) {
		return nil, &wire.RequestError{Code: "invalid_value", Param: "model", Message: "The model must name a published route."}
	}
	messages, ok := doc.Root().Lookup("messages")
	if !ok || messages.Kind() != oif.Array || len(messages.Elements()) == 0 {
		return nil, &wire.RequestError{Code: "invalid_value", Param: "messages", Message: "Converse requires a non-empty messages array."}
	}
	for _, message := range messages.Elements() {
		role, _ := message.Lookup("role")
		name, _ := role.Text()
		content, _ := message.Lookup("content")
		if name != "user" && name != "assistant" || content.Kind() != oif.Array || len(content.Elements()) == 0 {
			return nil, &wire.RequestError{Code: "invalid_value", Param: "messages", Message: "Converse messages require user or assistant roles and non-empty content."}
		}
	}
	return pathRequest(wire.Bedrock, model, stream, doc)
}

// Bedrock reranks through the Agent Runtime's Rerank API: one text query
// against inline text sources, scored by the reranking model the request names
// by ARN. AWS bills a query per hundred sources, so a rerank's usage is the
// queries its sources make.
//
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_agent-runtime_Rerank.html

// bedrockRerankSourcesPerQuery is how many sources AWS bills as one query.
const bedrockRerankSourcesPerQuery = 100

func encodeBedrockRerank(f Object, modelARN string) ([]byte, error) {
	var query string
	var documents []string
	if json.Unmarshal(f["query"], &query) != nil || json.Unmarshal(f["documents"], &documents) != nil {
		return nil, requestError("documents", "Bedrock reranks a text query against text documents.")
	}
	sources := make([]Object, len(documents))
	for i, document := range documents {
		sources[i] = Object{"type": raw("INLINE"), "inlineDocumentSource": raw(Object{"type": raw("TEXT"), "textDocument": raw(Object{"text": raw(document)})})}
	}
	configuration := Object{"modelConfiguration": raw(Object{"modelArn": raw(modelARN)})}
	if present(f["top_n"]) {
		configuration["numberOfResults"] = f["top_n"]
	}
	return json.Marshal(Object{
		"queries":                raw([]Object{{"type": raw("TEXT"), "textQuery": raw(Object{"text": raw(query)})}}),
		"sources":                raw(sources),
		"rerankingConfiguration": raw(Object{"type": raw("BEDROCK_RERANKING_MODEL"), "bedrockRerankingConfiguration": raw(configuration)}),
	})
}

// decodeBedrockRerank reads Bedrock's ranked sources as the OpenAI rerank
// result, with the documents the request sent where it asks for them.
func decodeBedrockRerank(body []byte, route string, request *wire.Request) (*wire.Completion, error) {
	f, err := object(body)
	if err != nil {
		return nil, protocolError("invalid rerank result")
	}
	if present(f["nextToken"]) {
		// Every result fits one response for the sources OLP sends.
		return nil, protocolError("Bedrock paginated a rerank result")
	}
	items := arr(f["results"])
	if len(items) == 0 {
		return nil, protocolError("missing rerank results")
	}
	texts := rerankDocumentTexts(request)
	results, err := rerankResults(items, "relevanceScore", false, request, texts)
	if err != nil {
		return nil, err
	}
	queries := strconv.Itoa((max(len(texts), 1) + bedrockRerankSourcesPerQuery - 1) / bedrockRerankSourcesPerQuery)
	return &wire.Completion{FinishReason: "stop", Usage: &wire.Usage{MediaUnits: &queries},
		Body: raw(Object{"object": raw("list"), "model": raw(route), "results": raw(results)})}, nil
}
