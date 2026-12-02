package protocols

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type Part struct{ Text, URL, MIME, Detail string }
type Message struct {
	Role, Name, ToolID string
	Parts              []Part
	Calls              []wire.ToolCall
}
type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}
type Generation struct {
	Messages   []Message
	Tools      []Tool
	Parameters Object
	Extensions []string
	Stream     bool
}

// reader consumes only represented semantics. Everything left over is a source
// extension, including unknown nested content and tool fields.
type reader struct {
	f    Object
	path string
	c    *Generation
}

func read(v json.RawMessage, path string, c *Generation) (*reader, error) {
	f, e := object(v)
	return &reader{f, path, c}, e
}
func (r *reader) take(k string) json.RawMessage { v := r.f[k]; delete(r.f, k); return v }
func (r *reader) finish() {
	for k, v := range r.f {
		if present(v) {
			r.c.Extensions = append(r.c.Extensions, r.path+"/"+k)
		}
	}
}

// ignoreDefault removes k when its value, as compact JSON, is value: what the
// field means when absent. A client that spells the default out, such as
// `"strict": false` or an empty `include` list, asks the target to preserve
// nothing, so it is not a source extension.
func (r *reader) ignoreDefault(k, value string) {
	v, ok := r.f[k]
	if !ok {
		return
	}
	if bytes.Equal(bytes.TrimSpace(v), []byte(value)) {
		delete(r.f, k)
		return
	}
	var compact bytes.Buffer
	if json.Compact(&compact, v) == nil && compact.String() == value {
		delete(r.f, k)
	}
}
func (r *reader) parameter(from, to string) {
	if v := r.take(from); present(v) {
		r.c.Parameters[to] = v
	}
}

func decodeCanonical(family wire.Format, fields Object) (*Generation, error) {
	c := &Generation{Parameters: Object{}}
	f := Object{}
	maps.Copy(f, fields)
	r := &reader{f: f, c: c}
	r.take("model")
	r.take("stream")
	r.take("stream_options")
	var err error
	switch family.Surface() {
	case "openai":
		err = decodeOpenAIGeneration(r, family)
	case "anthropic":
		err = decodeAnthropicGeneration(r)
	default:
		err = decodeGeminiGeneration(r)
	}
	if err != nil {
		return nil, err
	}
	r.finish()
	return r.c, nil
}

func decodeTool(t *reader) Tool {
	return Tool{Name: str(t.take("name")), Description: str(t.take("description")), Schema: t.take("parameters")}
}
func decodeParts(v json.RawMessage, family, path string, c *Generation) ([]Part, error) {
	if !present(v) {
		return nil, nil
	}
	var text string
	if json.Unmarshal(v, &text) == nil {
		return []Part{{Text: text}}, nil
	}
	values := arr(v)
	if values == nil {
		return nil, unsupported(path)
	}
	parts := make([]Part, 0, len(values))
	for i, v := range values {
		p := fmt.Sprintf("%s/%d", path, i)
		r, e := read(v, p, c)
		if e != nil {
			return nil, e
		}
		part, err := decodePartReader(r, family, p, c)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
		r.finish()
	}
	return parts, nil
}

func decodePartReader(r *reader, family, p string, c *Generation) (Part, error) {
	kind := str(r.take("type"))
	return decodePartReaderWithKind(r, kind, family, p, c)
}

func decodePartReaderWithKind(r *reader, kind, family, p string, c *Generation) (Part, error) {
	part := Part{}
	if family == "gemini" {
		if text := r.take("text"); present(text) {
			part.Text = str(text)
		} else if data := r.take("inlineData"); present(data) {
			s, e := read(data, p+"/inlineData", c)
			if e != nil {
				return Part{}, e
			}
			part.MIME = str(s.take("mimeType"))
			part.URL = "data:" + part.MIME + ";base64," + str(s.take("data"))
			s.finish()
		} else if data := r.take("fileData"); present(data) {
			s, e := read(data, p+"/fileData", c)
			if e != nil {
				return Part{}, e
			}
			part.MIME = str(s.take("mimeType"))
			part.URL = str(s.take("fileUri"))
			s.finish()
		} else {
			c.Extensions = append(c.Extensions, p)
		}
	} else {
		switch kind {
		case "text", "input_text", "output_text":
			part.Text = str(r.take("text"))
		case "image_url":
			s, e := read(r.take("image_url"), p+"/image_url", c)
			if e != nil {
				return Part{}, e
			}
			part.URL = str(s.take("url"))
			part.Detail = str(s.take("detail"))
			s.finish()
		case "input_image":
			part.URL = str(r.take("image_url"))
			part.Detail = str(r.take("detail"))
		case "image":
			s, e := read(r.take("source"), p+"/source", c)
			if e != nil {
				return Part{}, e
			}
			switch str(s.take("type")) {
			case "base64":
				part.MIME = str(s.take("media_type"))
				part.URL = "data:" + part.MIME + ";base64," + str(s.take("data"))
			case "url":
				part.URL = str(s.take("url"))
			default:
				c.Extensions = append(c.Extensions, p+"/source/type")
			}
			s.finish()
		default:
			c.Extensions = append(c.Extensions, p+"/type")
		}
	}
	if part.MIME == "" && strings.HasPrefix(part.URL, "data:") {
		part.MIME, _, _ = strings.Cut(strings.TrimPrefix(part.URL, "data:"), ";")
	}
	return part, nil
}

func encodeCanonical(c *Generation, family wire.Format, model, operation string) (Object, error) {
	count := operation == "token_count"
	if present(c.Parameters["reasoning_effort"]) && family != wire.Chat && family != wire.InputTokens && family != wire.Responses {
		return nil, unsupported("reasoning_effort")
	}
	switch family {
	case wire.Bedrock, wire.BedrockCount:
		return encodeBedrock(c, model, operation)
	case wire.Chat, wire.InputTokens:
		return encodeOpenAIGeneration(c, model, count)
	case wire.Responses:
		for key := range c.Parameters {
			if key != "max_output_tokens" && key != "temperature" && key != "top_p" && key != "tool_choice" && key != "parallel_tool_calls" && key != "reasoning_effort" {
				return nil, unsupported(key)
			}
		}
		out, err := encodeOpenAIGeneration(c, model, true)
		if err != nil {
			return nil, err
		}
		return maps.Collect(func(yield func(string, json.RawMessage) bool) {
			for key, value := range out {
				if !yield(key, value) {
					return
				}
			}
			for key, value := range c.Parameters {
				if key == "tool_choice" || key == "parallel_tool_calls" || key == "reasoning_effort" {
					continue
				}
				if !yield(key, value) {
					return
				}
			}
			yield("stream", raw(c.Stream))
		}), nil
	case wire.Anthropic, wire.AnthropicCount:
		return encodeAnthropicGeneration(c, model, count)
	case wire.Gemini, wire.GeminiCount:
		return encodeGeminiGeneration(c, model, count)
	default:
		return nil, unsupported("operation")
	}
}

func joinText(parts []Part) string {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

type (
	anthTextPart struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	anthImgURLSource struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	}
	anthImgB64Source struct {
		Data      string `json:"data"`
		MediaType string `json:"media_type"`
		Type      string `json:"type"`
	}
	anthImgPart struct {
		Source any    `json:"source"`
		Type   string `json:"type"`
	}
	gemTextPart struct {
		Text string `json:"text"`
	}
	gemInlineData struct {
		Data     string `json:"data"`
		MIMEType string `json:"mimeType"`
	}
	gemInlinePart struct {
		InlineData gemInlineData `json:"inlineData"`
	}
	gemFileData struct {
		FileURI  string `json:"fileUri"`
		MIMEType string `json:"mimeType"`
	}
	gemFilePart struct {
		FileData gemFileData `json:"fileData"`
	}
)

func encodeParts(parts []Part, family string) ([]any, error) {
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if p.Detail != "" {
			return nil, unsupported("image detail")
		}
		if p.URL == "" {
			if p.Text == "" {
				continue
			}
			if family == "anthropic" {
				out = append(out, anthTextPart{Text: p.Text, Type: "text"})
			} else {
				out = append(out, gemTextPart{Text: p.Text})
			}
			continue
		}
		if family == "anthropic" {
			var source any = anthImgURLSource{Type: "url", URL: p.URL}
			if strings.HasPrefix(p.URL, "data:") {
				_, data, ok := strings.Cut(p.URL, ";base64,")
				if !ok || p.MIME == "" {
					return nil, unsupported("image data")
				}
				source = anthImgB64Source{Data: data, MediaType: p.MIME, Type: "base64"}
			}
			out = append(out, anthImgPart{Source: source, Type: "image"})
		} else {
			if p.MIME == "" {
				return nil, unsupported("image MIME type")
			}
			if strings.HasPrefix(p.URL, "data:") {
				_, data, ok := strings.Cut(p.URL, ";base64,")
				if !ok {
					return nil, unsupported("image data")
				}
				out = append(out, gemInlinePart{InlineData: gemInlineData{Data: data, MIMEType: p.MIME}})
			} else {
				out = append(out, gemFilePart{FileData: gemFileData{FileURI: p.URL, MIMEType: p.MIME}})
			}
		}
	}
	return out, nil
}
