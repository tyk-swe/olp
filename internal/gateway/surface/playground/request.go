package playground

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ids"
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

const MaxAttachmentsPerMessage = 5

var allowedImageMIMEs = []string{
	"image/jpeg",
	"image/png",
	"image/gif",
	"image/webp",
}

type attachment struct {
	URL      string `json:"url"`
	MIMEType string `json:"mime_type,omitempty"`
	Filename string `json:"filename,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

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

type toolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type message struct {
	Role        string       `json:"role"`
	Content     string       `json:"content"`
	Attachments []attachment `json:"attachments,omitempty"`
	ToolCallID  string       `json:"tool_call_id,omitempty"`
	ToolCalls   []toolCall   `json:"tool_calls,omitempty"`
}

type runLimits struct {
	MaxIterations      *int64 `json:"max_iterations,omitempty"`
	MaxToolCalls       *int64 `json:"max_tool_calls,omitempty"`
	MaxDurationSeconds *int64 `json:"max_duration_seconds,omitempty"`
}

type request struct {
	Model             string               `json:"model"`
	Operation         string               `json:"operation"`
	Input             string               `json:"input"`
	Attachments       []attachment         `json:"attachments,omitempty"`
	System            *string              `json:"system"`
	Messages          []message            `json:"messages"`
	Request           json.RawMessage      `json:"request"`
	Stream            *bool                `json:"stream"`
	Surface           *string              `json:"surface"`
	Temperature       *float64             `json:"temperature"`
	TopP              *float64             `json:"top_p"`
	MaxOutputTokens   *int64               `json:"max_output_tokens"`
	Tools             []tool               `json:"tools"`
	ToolChoice        json.RawMessage      `json:"tool_choice,omitempty"`
	MCPServers        []string             `json:"mcp_servers,omitempty"`
	Toolsets          []string             `json:"toolsets,omitempty"`
	ToolExecutionMode *string              `json:"tool_execution_mode,omitempty"`
	RunLimits         *runLimits           `json:"run_limits,omitempty"`
	ApprovedTools     []string             `json:"approved_tools,omitempty"`
	ResponseFormat    *format              `json:"response_format"`
	Routing           *routing.Preferences `json:"routing"`
}

func (in *request) hasAttachedTools() bool {
	return len(in.MCPServers) > 0 || len(in.Toolsets) > 0
}

func (in *request) toolExecutionMode() string {
	if in.ToolExecutionMode == nil || strings.TrimSpace(*in.ToolExecutionMode) == "" {
		return ToolModeValidate
	}
	return strings.TrimSpace(*in.ToolExecutionMode)
}

func hasRawValue(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func validateToolChoice(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var mode string
	if err := json.Unmarshal(trimmed, &mode); err == nil {
		if slices.Contains([]string{"auto", "none", "required"}, mode) {
			return nil
		}
		return problem.Invalid("tool_choice", "tool_choice must be auto, none, required, or a function tool choice")
	}
	var named struct {
		Type     string `json:"type"`
		Function *struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(trimmed, &named); err != nil {
		return problem.Invalid("tool_choice", "tool_choice must be auto, none, required, or a function tool choice")
	}
	if named.Type != "function" || named.Function == nil || strings.TrimSpace(named.Function.Name) == "" {
		return problem.Invalid("tool_choice", "named tool_choice must have type function and a non-empty function.name")
	}
	return nil
}

func chatMessageContent(text string, attachments []attachment) any {
	if len(attachments) == 0 {
		return text
	}
	parts := make([]map[string]any, 0, len(attachments)+1)
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for _, att := range attachments {
		imgURL := map[string]any{"url": strings.TrimSpace(att.URL)}
		if att.Detail != "" {
			imgURL["detail"] = att.Detail
		}
		parts = append(parts, map[string]any{"type": "image_url", "image_url": imgURL})
	}
	return parts
}

// chatBody translates the playground request into a native chat request.
func (in *request) chatBody(extraTools []tool) ([]byte, error) {
	msgs := make([]map[string]any, 0, len(in.Messages)+2)
	if in.System != nil && strings.TrimSpace(*in.System) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": *in.System})
	}
	if len(in.Messages) > 0 {
		for _, m := range in.Messages {
			msg := map[string]any{"role": m.Role, "content": chatMessageContent(m.Content, m.Attachments)}
			if m.Role == "tool" {
				msg["tool_call_id"] = strings.TrimSpace(m.ToolCallID)
			}
			if m.Role == "assistant" && len(m.ToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := tc.Arguments
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					calls = append(calls, map[string]any{
						"id":   strings.TrimSpace(tc.ID),
						"type": "function",
						"function": map[string]any{
							"name":      strings.TrimSpace(tc.Name),
							"arguments": args,
						},
					})
				}
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		}
	} else {
		msgs = append(msgs, map[string]any{"role": "user", "content": chatMessageContent(in.Input, in.Attachments)})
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
	if len(in.Tools)+len(extraTools) > 0 {
		tools := make([]map[string]any, 0, len(in.Tools)+len(extraTools))
		for _, t := range in.Tools {
			fn := map[string]any{"name": t.Name, "parameters": t.InputSchema}
			if t.Description != nil {
				fn["description"] = *t.Description
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		for _, t := range extraTools {
			fn := map[string]any{"name": t.Name, "parameters": t.InputSchema}
			if t.Description != nil {
				fn["description"] = *t.Description
			}
			tools = append(tools, map[string]any{"type": "function", "function": fn})
		}
		body["tools"] = tools
	}
	if hasRawValue(in.ToolChoice) {
		body["tool_choice"] = in.ToolChoice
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

func validateAttachments(field string, attachments []attachment) (int, error) {
	if len(attachments) > MaxAttachmentsPerMessage {
		return 0, problem.Invalid(field, "at most 5 image attachments are allowed per message")
	}
	totalBytes := 0
	for i, att := range attachments {
		rawURL := strings.TrimSpace(att.URL)
		if rawURL == "" {
			return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" url is required")
		}
		totalBytes += len(rawURL) + len(att.Filename) + len(att.MIMEType) + len(att.Detail)
		if att.Detail != "" && !slices.Contains([]string{"auto", "low", "high"}, att.Detail) {
			return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" detail must be auto, low, or high")
		}
		if len(rawURL) >= 5 && strings.EqualFold(rawURL[:5], "data:") {
			header, data, ok := strings.Cut(rawURL[5:], ",")
			if !ok || data == "" {
				return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" must be a valid base64 data URL")
			}
			parts := strings.Split(header, ";")
			mimeType := strings.ToLower(strings.TrimSpace(parts[0]))
			if !slices.Contains(allowedImageMIMEs, mimeType) {
				return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" MIME type must be image/jpeg, image/png, image/gif, or image/webp")
			}
			isBase64 := false
			for _, param := range parts[1:] {
				if strings.EqualFold(strings.TrimSpace(param), "base64") {
					isBase64 = true
					break
				}
			}
			if !isBase64 {
				return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" data URL must be base64-encoded")
			}
			if _, err := base64.StdEncoding.DecodeString(data); err != nil {
				return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" contains invalid base64 image data")
			}
			if att.MIMEType != "" && !strings.EqualFold(strings.TrimSpace(att.MIMEType), mimeType) {
				return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" mime_type must match the data URL MIME type")
			}
			continue
		}
		parsedURL, err := url.Parse(rawURL)
		if err != nil || !strings.EqualFold(parsedURL.Scheme, "https") || parsedURL.Host == "" {
			return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" url must be a valid https:// URL or base64 data URL")
		}
		if att.MIMEType != "" && !slices.Contains(allowedImageMIMEs, strings.ToLower(strings.TrimSpace(att.MIMEType))) {
			return 0, problem.Invalid(field, "attachment "+strconv.Itoa(i)+" MIME type must be image/jpeg, image/png, image/gif, or image/webp")
		}
	}
	return totalBytes, nil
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
		if in.Input != "" || len(in.Attachments) > 0 || len(in.Messages) > 0 || in.System != nil || in.TopP != nil || len(in.Tools) > 0 || hasRawValue(in.ToolChoice) || in.hasAttachedTools() || in.ToolExecutionMode != nil || in.RunLimits != nil || len(in.ApprovedTools) > 0 || in.ResponseFormat != nil || in.Temperature != nil || in.MaxOutputTokens != nil {
			return problem.Invalid("request", "request cannot be combined with input, attachments, messages, system, top_p, tools, tool_choice, mcp_servers, toolsets, tool_execution_mode, run_limits, approved_tools, response_format, temperature, or max_output_tokens")
		}
	} else {
		if (in.Input != "" || len(in.Attachments) > 0) && len(in.Messages) > 0 {
			return problem.Invalid("messages", "messages cannot be combined with input or attachments")
		}
		if in.Input == "" && len(in.Attachments) == 0 && len(in.Messages) == 0 {
			return problem.Invalid("input", "input or messages is required")
		}
		totalPayloadBytes := len(in.Input)
		if in.System != nil {
			totalPayloadBytes += len(*in.System)
		}
		if len(in.Attachments) > 0 {
			n, err := validateAttachments("attachments", in.Attachments)
			if err != nil {
				return err
			}
			totalPayloadBytes += n
		}
		for i, m := range in.Messages {
			if !slices.Contains([]string{"system", "user", "assistant", "tool"}, m.Role) {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" role must be system, user, assistant, or tool")
			}
			if m.Role == "tool" {
				if strings.TrimSpace(m.ToolCallID) == "" {
					return problem.Invalid("messages", "message "+strconv.Itoa(i)+" tool_call_id is required for tool messages")
				}
			} else if strings.TrimSpace(m.ToolCallID) != "" {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" tool_call_id is supported on tool messages only")
			}
			if m.Role != "assistant" && len(m.ToolCalls) > 0 {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" tool_calls are supported on assistant messages only")
			}
			for _, tc := range m.ToolCalls {
				if strings.TrimSpace(tc.ID) == "" || strings.TrimSpace(tc.Name) == "" {
					return problem.Invalid("messages", "message "+strconv.Itoa(i)+" tool_calls require id and name")
				}
				totalPayloadBytes += len(tc.ID) + len(tc.Name) + len(tc.Arguments)
			}
			if m.Content == "" && len(m.Attachments) == 0 && !(m.Role == "assistant" && len(m.ToolCalls) > 0) {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" content or attachments is required")
			}
			if m.Role != "user" && len(m.Attachments) > 0 {
				return problem.Invalid("messages", "message "+strconv.Itoa(i)+" attachments are supported on user messages only")
			}
			totalPayloadBytes += len(m.Content) + len(m.ToolCallID)
			if len(m.Attachments) > 0 {
				n, err := validateAttachments("messages", m.Attachments)
				if err != nil {
					return err
				}
				totalPayloadBytes += n
			}
		}
		if totalPayloadBytes >= BodyLimit {
			field := "attachments"
			if len(in.Messages) > 0 {
				field = "messages"
			}
			return problem.Invalid(field, "request payload with image attachments must be under 10 MiB")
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
	if len(in.MCPServers) > MaxAttachedMCPServers {
		return problem.Invalid("mcp_servers", "at most 16 MCP servers can be attached")
	}
	if err := validateUniqueUUIDs("mcp_servers", in.MCPServers); err != nil {
		return err
	}
	if len(in.Toolsets) > MaxAttachedToolsets {
		return problem.Invalid("toolsets", "at most 16 toolsets can be attached")
	}
	if err := validateUniqueUUIDs("toolsets", in.Toolsets); err != nil {
		return err
	}
	if in.hasAttachedTools() && in.operation() != "generation" {
		return problem.Invalid("operation", "mcp_servers and toolsets are supported on generation only")
	}
	if in.ToolExecutionMode != nil {
		mode := strings.TrimSpace(*in.ToolExecutionMode)
		if mode != ToolModeValidate && mode != ToolModeLive {
			return problem.Invalid("tool_execution_mode", `tool_execution_mode must be "validate" or "live"`)
		}
	}
	if in.RunLimits != nil {
		if in.RunLimits.MaxIterations != nil && (*in.RunLimits.MaxIterations < 1 || *in.RunLimits.MaxIterations > MaxIterationsLimit) {
			return problem.Invalid("run_limits", "max_iterations must be between 1 and 16")
		}
		if in.RunLimits.MaxToolCalls != nil && (*in.RunLimits.MaxToolCalls < 1 || *in.RunLimits.MaxToolCalls > MaxToolCallsLimit) {
			return problem.Invalid("run_limits", "max_tool_calls must be between 1 and 32")
		}
		if in.RunLimits.MaxDurationSeconds != nil && (*in.RunLimits.MaxDurationSeconds < 1 || *in.RunLimits.MaxDurationSeconds > MaxDurationSecondsLimit) {
			return problem.Invalid("run_limits", "max_duration_seconds must be between 1 and 120")
		}
	}
	if len(in.ApprovedTools) > 128 {
		return problem.Invalid("approved_tools", "at most 128 approved_tools are allowed")
	}
	seenInlineTools := make(map[string]struct{}, len(in.Tools))
	for i, tool := range in.Tools {
		name := strings.TrimSpace(tool.Name)
		if name == "" || len(tool.InputSchema) == 0 {
			return problem.Invalid("tools", "tool "+strconv.Itoa(i)+" needs a name and an input_schema")
		}
		if _, dup := seenInlineTools[name]; dup {
			return problem.Invalid("tools", "duplicate tool name "+strconv.Quote(name))
		}
		seenInlineTools[name] = struct{}{}
	}
	if hasRawValue(in.ToolChoice) {
		if len(in.Tools) == 0 {
			return problem.Invalid("tool_choice", "tool_choice requires at least one tool")
		}
		if err := validateToolChoice(in.ToolChoice); err != nil {
			return err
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

func validateUniqueUUIDs(field string, values []string) error {
	seen := make(map[string]struct{}, len(values))
	for i, raw := range values {
		trimmed := strings.TrimSpace(raw)
		if !ids.Valid(trimmed) {
			return problem.Invalid(field, field+"["+strconv.Itoa(i)+"] must be a valid UUID")
		}
		if _, dup := seen[trimmed]; dup {
			return problem.Invalid(field, field+" must not contain duplicate IDs")
		}
		seen[trimmed] = struct{}{}
	}
	return nil
}

func (in *request) parse(operation, mode string, run *kernel.MemberGeneration, extraTools ...tool) (kernel.ParsedRequest, error) {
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
	body, err := in.chatBody(extraTools)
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
