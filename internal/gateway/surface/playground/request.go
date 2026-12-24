package playground

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/prompts"
	"github.com/tyk-swe/olp/internal/routing"
)

type tool struct {
	Name        string          `json:"name"`
	InputSchema json.RawMessage `json:"input_schema"`
	Description *string         `json:"description"`
}

type format struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Schema      json.RawMessage `json:"schema"`
	Strict      *bool           `json:"strict"`
	Description *string         `json:"description"`
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type request struct {
	Model           string               `json:"model"`
	Operation       string               `json:"operation"`
	Input           string               `json:"input"`
	System          *string              `json:"system"`
	Messages        []message            `json:"messages"`
	Request         json.RawMessage      `json:"request"`
	Stream          *bool                `json:"stream"`
	Surface         *string              `json:"surface"`
	Temperature     *float64             `json:"temperature"`
	TopP            *float64             `json:"top_p"`
	MaxOutputTokens *int64               `json:"max_output_tokens"`
	Tools           []tool               `json:"tools"`
	ResponseFormat  *format              `json:"response_format"`
	Routing         *routing.Preferences `json:"routing"`
}

// chatBody translates the playground request into a native chat request.
func (in *request) chatBody() ([]byte, error) {
	msgs := make([]map[string]any, 0, len(in.Messages)+2)
	if in.System != nil && strings.TrimSpace(*in.System) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": *in.System})
	}
	if len(in.Messages) > 0 {
		for _, m := range in.Messages {
			msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
		}
	} else {
		msgs = append(msgs, map[string]any{"role": "user", "content": in.Input})
	}
	body := map[string]any{
		"model":    in.Model,
		"messages": msgs,
	}
	if in.Stream != nil && *in.Stream {
		body["stream"] = true
	}
	if in.Temperature != nil {
		body["temperature"] = *in.Temperature
	}
	if in.TopP != nil {
		body["top_p"] = *in.TopP
	}
	if in.MaxOutputTokens != nil {
		body["max_completion_tokens"] = *in.MaxOutputTokens
	}
	if len(in.Tools) > 0 {
		tools := make([]map[string]any, 0, len(in.Tools))
		for _, tool := range in.Tools {
			fn := map[string]any{"name": tool.Name, "parameters": tool.InputSchema}
			if tool.Description != nil {
				fn["description"] = *tool.Description
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		body["tools"] = tools
	}
	if f := in.ResponseFormat; f != nil {
		switch f.Type {
		case "text", "json_object":
			body["response_format"] = map[string]any{"type": f.Type}
		case "json_schema":
			schema := map[string]any{"name": f.Name, "schema": f.Schema}
			if f.Strict != nil {
				schema["strict"] = *f.Strict
			}
			if f.Description != nil {
				schema["description"] = *f.Description
			}
			body["response_format"] = map[string]any{"type": "json_schema", "json_schema": schema}
		}
	}
	return json.Marshal(body)
}

func (in *request) operation() string {
	if in.Operation == "" {
		return "generation"
	}
	return in.Operation
}

func (in *request) surface() string {
	if in.Surface == nil {
		return "openai"
	}
	return *in.Surface
}

func (in *request) validate(streaming bool) error {
	switch in.operation() {
	case "generation", "token_count", "embeddings", "moderation", "rerank":
	default:
		return problem.Invalid("operation", "operation must be generation, token_count, embeddings, moderation, or rerank")
	}
	switch {
	case strings.TrimSpace(in.Model) == "":
		return problem.Invalid("model", "model is required")
	case in.Surface != nil && !slices.Contains([]string{"openai", "anthropic", "gemini"}, *in.Surface):
		return problem.Invalid("surface", "surface must be openai, anthropic, or gemini")
	case in.Temperature != nil && (*in.Temperature < 0 || *in.Temperature > 2):
		return problem.Invalid("temperature", "temperature must be between 0 and 2")
	case in.TopP != nil && (*in.TopP < 0 || *in.TopP > 1):
		return problem.Invalid("top_p", "top_p must be between 0 and 1")
	case in.MaxOutputTokens != nil && (*in.MaxOutputTokens < 1 || *in.MaxOutputTokens > 1<<20):
		return problem.Invalid("max_output_tokens", "max_output_tokens must be between 1 and 1048576")
	case len(in.Tools) > 128:
		return problem.Invalid("tools", "at most 128 tools are allowed")
	}
	if in.Request != nil {
		if in.Input != "" || len(in.Messages) > 0 || in.System != nil || in.TopP != nil || len(in.Tools) > 0 || in.ResponseFormat != nil || in.Temperature != nil || in.MaxOutputTokens != nil {
			return problem.Invalid("request", "request cannot be combined with input, messages, system, top_p, tools, response_format, temperature, or max_output_tokens")
		}
	} else {
		if in.Input != "" && len(in.Messages) > 0 {
			return problem.Invalid("messages", "messages cannot be combined with input")
		}
		if in.Input == "" && len(in.Messages) == 0 {
			return problem.Invalid("input", "input or messages is required")
		}
		for i, m := range in.Messages {
			if !slices.Contains([]string{"system", "user", "assistant"}, m.Role) {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" role must be system, user, or assistant")
			}
			if m.Content == "" {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" content is required")
			}
		}
		if in.operation() != "generation" {
			return problem.Invalid("operation", "non-generation operations require a raw request document")
		}
	}
	if streaming {
		if in.Stream == nil || !*in.Stream {
			return problem.Invalid("stream", "stream must be true for the streaming playground")
		}
		if in.operation() != "generation" {
			return problem.Invalid("operation", "streaming supports generation only")
		}
	} else if in.Stream != nil && *in.Stream {
		return problem.Invalid("stream", "streaming requests use the streaming playground endpoint")
	}
	if in.operation() != "generation" && in.operation() != "token_count" && in.surface() != "openai" {
		return problem.Invalid("surface", "this operation is available on the openai surface only")
	}
	if err := in.Routing.Validate("routing"); err != nil {
		return err
	}
	for i, tool := range in.Tools {
		if strings.TrimSpace(tool.Name) == "" || len(tool.InputSchema) == 0 {
			return problem.Invalid("tools", "tool "+strconv.Itoa(i)+" needs a name and an input_schema")
		}
	}
	if f := in.ResponseFormat; f != nil {
		switch f.Type {
		case "text", "json_object":
		case "json_schema":
			if strings.TrimSpace(f.Name) == "" || len(f.Schema) == 0 {
				return problem.Invalid("response_format", "json_schema formats need a name and a schema")
			}
		default:
			return problem.Invalid("response_format", "unsupported response_format type")
		}
	}
	return nil
}

func (in *request) parse(operation, mode string, run *kernel.MemberGeneration) (kernel.ParsedRequest, error) {
	if in.Request != nil {
		family := protocols.WireFamily(in.surface(), "", wire.Chat)
		if family == wire.Gemini && mode == "streaming" {
			family = wire.GeminiStream
		}
		doc, err := protocols.ParseSource(family, in.Request)
		if err != nil {
			e := fault.Request(err)
			return kernel.ParsedRequest{}, problem.Fail(e.Status, e.Code, e.Message)
		}
		if operation == "generation" {
			if family == wire.Chat {
				if !prompts.Referenced(doc, wire.Chat) {
					if prompts.Referenced(doc, wire.Responses) {
						family = wire.Responses
					}
				}
			}
			if prompts.Referenced(doc, family) {
				bindings := []oif.Change{}
				if family == wire.Gemini || family == wire.GeminiStream {
					for _, name := range []string{"model", "stream"} {
						if _, ok := doc.Root().Lookup(name); ok {
							bindings = append(bindings, oif.Change{Pointer: "/" + name, Remove: true, Origin: oif.IdentityBinding, Reason: "playground route and mode binding"})
						}
					}
				} else {
					model, _ := json.Marshal(in.Model)
					stream, _ := json.Marshal(mode == "streaming")
					bindings = []oif.Change{
						{Pointer: "/model", Value: string(model), Origin: oif.IdentityBinding, Reason: "playground route binding"},
						{Pointer: "/stream", Value: string(stream), Origin: oif.TransportOption, Reason: "playground mode binding"},
					}
				}
				parsed, e := run.ExpandPrompt(family, doc, in.Model, bindings)
				if e != nil {
					return kernel.ParsedRequest{}, problem.Fail(e.Status, e.Code, e.Message)
				}
				return parsed, nil
			}
		}
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(in.Request, &fields); err != nil || fields == nil {
			return kernel.ParsedRequest{}, problem.Invalid("request", "request must be a JSON object")
		}
		if in.surface() == "gemini" {
			delete(fields, "model")
			delete(fields, "stream")
		} else {
			fields["model"], _ = json.Marshal(in.Model)
			fields["stream"], _ = json.Marshal(mode == "streaming")
		}
		data, _ := json.Marshal(fields)
		parsed, err := protocols.SimulationRequest(data, operation, in.surface(), mode, in.Model)
		if err != nil {
			return kernel.ParsedRequest{}, problem.Fail(http.StatusUnprocessableEntity, "validation_failed", err.Error())
		}
		return kernel.ParsedRequest{Request: parsed, Decoded: int64(len(data))}, nil
	}
	body, err := in.chatBody()
	if err != nil {
		return kernel.ParsedRequest{}, problem.Invalid("input", "the request could not be encoded")
	}
	parsed, err := openai.Parse(wire.Chat, body)
	if err != nil {
		return kernel.ParsedRequest{}, problem.Fail(http.StatusUnprocessableEntity, "validation_failed", err.Error())
	}
	if in.Surface != nil && (*in.Surface == "anthropic" || *in.Surface == "gemini") {
		kind := *in.Surface
		if in.MaxOutputTokens == nil {
			fields := parsed.Document()
			fields["max_completion_tokens"] = json.RawMessage("4096")
			body, _ = json.Marshal(fields)
			parsed, _ = openai.Parse(wire.Chat, body)
		}
		encoded, encodedWire, e := protocols.Encode(parsed, kind, kind, in.Model, nil)
		if e != nil {
			return kernel.ParsedRequest{}, problem.Invalid("input", e.Error())
		}
		parsed, e = protocols.Parse(encodedWire, encoded, in.Model)
		if e != nil {
			return kernel.ParsedRequest{}, problem.Invalid("input", e.Error())
		}
	}
	return kernel.ParsedRequest{Request: parsed}, nil
}
