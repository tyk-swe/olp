package upstream

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/mcp/stdio"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

var ErrTransport = errors.New("upstream MCP transport failed")

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return "upstream MCP RPC error " + strconv.Itoa(e.Code)
}

// ReflectsCredential checks decoded diagnostics, including escaped JSON keys and values.
func (e *RPCError) ReflectsCredential(credential []byte) bool {
	if len(credential) == 0 {
		return false
	}
	token := string(credential)
	if reflectsCredential(e.Message, token) {
		return true
	}
	var data any
	return len(e.Data) > 0 && (json.Unmarshal(e.Data, &data) != nil || reflectsCredential(data, token))
}

type ExecutableStarter interface {
	Start(context.Context, *routing.MCPStdioBinding, time.Duration) (*stdio.Process, error)
}

type TransportOptions struct {
	Stdio       *routing.MCPStdioBinding
	Executables ExecutableStarter
	ClientName  string
	Timeout     time.Duration
	Transport   routing.MCPTransport
}

type Dial func(context.Context, string, []byte, TransportOptions) (Upstream, error)

func NewDialer(policy *egress.Policy, executables ExecutableStarter) Dial {
	return func(ctx context.Context, endpoint string, credential []byte, options TransportOptions) (Upstream, error) {
		return dialTransport(ctx, policy, endpoint, credential, executables, options)
	}
}

type ListedTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type ToolList struct {
	Tools      []ListedTool `json:"tools"`
	NextCursor string       `json:"nextCursor"`
}

type ResourceContents struct {
	URI      string          `json:"uri"`
	MimeType string          `json:"mimeType,omitempty"`
	Text     *string         `json:"text,omitempty"`
	Blob     *string         `json:"blob,omitempty"`
	Meta     json.RawMessage `json:"_meta,omitempty"`
}

type ResourceIcon struct {
	Src      string   `json:"src"`
	MimeType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
	Theme    string   `json:"theme,omitempty"`
}

type ToolContent struct {
	Type        string            `json:"type"`
	Text        string            `json:"text,omitempty"`
	Data        string            `json:"data,omitempty"`
	MimeType    string            `json:"mimeType,omitempty"`
	Resource    *ResourceContents `json:"resource,omitempty"`
	URI         string            `json:"uri,omitempty"`
	Name        string            `json:"name,omitempty"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Size        *int64            `json:"size,omitempty"`
	Icons       []ResourceIcon    `json:"icons,omitempty"`
	Annotations json.RawMessage   `json:"annotations,omitempty"`
	Meta        json.RawMessage   `json:"_meta,omitempty"`
}

type ToolResult struct {
	Content           []ToolContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	Meta              json.RawMessage `json:"_meta,omitempty"`
}

// ReflectsCredential reports whether any decoded content or structured payload echoes the stored credential.
func (r ToolResult) ReflectsCredential(credential []byte) bool {
	if len(credential) == 0 {
		return false
	}
	token := string(credential)
	encoded, err := json.Marshal(r)
	if err != nil {
		return true
	}
	if bytes.Contains(encoded, credential) {
		return true
	}
	var decoded any
	return json.Unmarshal(encoded, &decoded) != nil || reflectsCredential(decoded, token)
}

type toolListParams struct {
	Cursor string `json:"cursor,omitempty"`
}

type toolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type clientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type initializeParams struct {
	ProtocolVersion string     `json:"protocolVersion"`
	Capabilities    struct{}   `json:"capabilities"`
	ClientInfo      clientInfo `json:"clientInfo"`
}

type Upstream interface {
	Protocol() string
	ListTools(ctx context.Context, cursor string) (ToolList, error)
	CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error)
	ListChanged() bool
	Close(ctx context.Context)
}

var _ Upstream = (*transport)(nil)

type connection interface {
	exchange(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error)
	changed() bool
	close(context.Context, string)
}

type transport struct {
	wire     connection
	protocol string
	nextID   atomic.Int64
}

func (c *transport) ListChanged() bool         { return c.wire.changed() }
func (c *transport) Close(ctx context.Context) { c.wire.close(ctx, c.protocol) }

func dialTransport(ctx context.Context, policy *egress.Policy, endpoint string, credential []byte, executables ExecutableStarter, opts TransportOptions) (*transport, error) {
	if opts.ClientName == "" || opts.Timeout <= 0 {
		return nil, ErrTransport
	}
	if opts.Transport == routing.MCPStdio {
		return dialStdio(ctx, executables, opts)
	}
	if policy == nil {
		return nil, ErrTransport
	}
	u, err := policy.ValidateEndpoint(endpoint)
	if err != nil {
		return nil, ErrTransport
	}
	if opts.Transport.OrDefault() != routing.MCPStreamableHTTP {
		return nil, ErrTransport
	}
	c := &transport{wire: &httpConnection{client: policy.Client(opts.Timeout), endpoint: u.String(), token: string(credential)}}
	return finishTransport(ctx, c, opts)
}

func finishTransport(ctx context.Context, c *transport, opts TransportOptions) (*transport, error) {
	c.nextID.Store(1)
	var init struct {
		Protocol     string `json:"protocolVersion"`
		Capabilities struct {
			Tools json.RawMessage `json:"tools"`
		} `json:"capabilities"`
	}
	requested := messages.SupportedProtocols()[0]
	if err := exchange(ctx, c, 1, "initialize", initializeParams{ProtocolVersion: requested, ClientInfo: clientInfo{Name: opts.ClientName, Version: "1"}}, &init); err != nil || !slices.Contains(messages.SupportedProtocols(), init.Protocol) || len(init.Capabilities.Tools) == 0 || string(init.Capabilities.Tools) == "null" {
		c.Close(ctx)
		return nil, ErrTransport
	}
	c.protocol = init.Protocol
	if err := exchange[json.RawMessage, json.RawMessage](ctx, c, 0, "notifications/initialized", nil, nil); err != nil {
		c.Close(ctx)
		return nil, ErrTransport
	}
	return c, nil
}

func (c *transport) Protocol() string { return c.protocol }

func (c *transport) ListTools(ctx context.Context, cursor string) (ToolList, error) {
	out := ToolList{}
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "tools/list", toolListParams{Cursor: cursor}, &out); err != nil {
		return ToolList{}, err
	}
	return out, nil
}

func (c *transport) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "tools/call", toolCallParams{Name: name, Arguments: arguments}, &raw); err != nil {
		return ToolResult{}, err
	}
	return decodeToolResult(raw)
}

func exchange[P, R any](ctx context.Context, c *transport, id int, method string, params P, out *R) error {
	encoded, err := json.Marshal(params)
	if err != nil {
		return ErrTransport
	}
	parameters := func() json.RawMessage {
		if bytes.Equal(encoded, []byte("null")) {
			return nil
		}
		return encoded
	}()
	reply, err := c.wire.exchange(ctx, c.protocol, id, method, parameters)
	if err != nil || id == 0 {
		return err
	}
	return decodeResult(reply, id, out)
}

func matchingReply(raw []byte, id int) (messages.Message, bool) {
	reply, code := messages.Parse(raw, oif.Limits{MaxBytes: 1 << 20, MaxDepth: 64, MaxNodes: 1 << 16})
	if code != 0 || reply.Kind != messages.Response || string(reply.ID) != strconv.Itoa(id) {
		return messages.Message{}, false
	}
	return reply, true
}

func decodeRPCError(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ErrTransport
	}
	var payload struct {
		Code    *int            `json:"code"`
		Message *string         `json:"message"`
		Data    json.RawMessage `json:"data,omitempty"`
	}
	if oif.DecodeStrict(trimmed, &payload) != nil || payload.Code == nil || payload.Message == nil {
		return ErrTransport
	}
	var data json.RawMessage
	if len(payload.Data) > 0 {
		trimmedData := bytes.TrimSpace(payload.Data)
		if !json.Valid(trimmedData) {
			return ErrTransport
		}
		data = bytes.Clone(trimmedData)
	}
	return &RPCError{Code: *payload.Code, Message: *payload.Message, Data: data}
}

func matchingResult(raw []byte, id int) (json.RawMessage, error) {
	reply, ok := matchingReply(raw, id)
	if !ok {
		return nil, ErrTransport
	}
	if len(reply.Error) != 0 {
		return nil, decodeRPCError(reply.Error)
	}
	if len(reply.Result) == 0 || bytes.Equal(reply.Result, []byte("null")) {
		return nil, ErrTransport
	}
	return reply.Result, nil
}

func decodeResult[T any](raw []byte, id int, out *T) error {
	result, err := matchingResult(raw, id)
	if err != nil {
		return err
	}
	if json.Unmarshal(result, out) != nil {
		return ErrTransport
	}
	return nil
}

func optionalJSONObject(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, true
	}
	if trimmed[0] != '{' {
		return nil, false
	}
	return bytes.Clone(trimmed), true
}

type rawResourceContents struct {
	URI      *string         `json:"uri"`
	MimeType *string         `json:"mimeType,omitempty"`
	Text     *string         `json:"text,omitempty"`
	Blob     *string         `json:"blob,omitempty"`
	Meta     json.RawMessage `json:"_meta,omitempty"`
}

type rawResourceIcon struct {
	Src      *string  `json:"src"`
	MimeType *string  `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
	Theme    *string  `json:"theme,omitempty"`
}

func decodeResourceContents(raw *rawResourceContents) (*ResourceContents, bool) {
	if raw == nil || raw.URI == nil || *raw.URI == "" {
		return nil, false
	}
	if (raw.Text == nil) == (raw.Blob == nil) {
		return nil, false
	}
	if raw.Blob != nil {
		if _, err := base64.StdEncoding.DecodeString(*raw.Blob); err != nil {
			return nil, false
		}
	}
	meta, ok := optionalJSONObject(raw.Meta)
	if !ok {
		return nil, false
	}
	return &ResourceContents{
		URI:      *raw.URI,
		MimeType: ptr.Value(raw.MimeType),
		Text:     ptr.Clone(raw.Text),
		Blob:     ptr.Clone(raw.Blob),
		Meta:     meta,
	}, true
}

func decodeResourceIcons(raw *[]*rawResourceIcon) ([]ResourceIcon, bool) {
	if raw == nil {
		return nil, true
	}
	icons := make([]ResourceIcon, 0, len(*raw))
	for _, item := range *raw {
		if item == nil || item.Src == nil || *item.Src == "" {
			return nil, false
		}
		theme := ptr.Value(item.Theme)
		if theme != "" && theme != "light" && theme != "dark" {
			return nil, false
		}
		icons = append(icons, ResourceIcon{
			Src:      *item.Src,
			MimeType: ptr.Value(item.MimeType),
			Sizes:    slices.Clone(item.Sizes),
			Theme:    theme,
		})
	}
	return icons, true
}

func decodeToolResult(raw json.RawMessage) (ToolResult, error) {
	var result struct {
		Content []struct {
			Type        string               `json:"type"`
			Text        *string              `json:"text,omitempty"`
			Data        *string              `json:"data,omitempty"`
			MimeType    *string              `json:"mimeType,omitempty"`
			Resource    *rawResourceContents `json:"resource,omitempty"`
			URI         *string              `json:"uri,omitempty"`
			Name        *string              `json:"name,omitempty"`
			Title       *string              `json:"title,omitempty"`
			Description *string              `json:"description,omitempty"`
			Size        *int64               `json:"size,omitempty"`
			Icons       *[]*rawResourceIcon  `json:"icons,omitempty"`
			Annotations json.RawMessage      `json:"annotations,omitempty"`
			Meta        json.RawMessage      `json:"_meta,omitempty"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
		IsError           bool            `json:"isError,omitempty"`
		Meta              json.RawMessage `json:"_meta,omitempty"`
	}
	if oif.DecodeStrict(raw, &result) != nil || result.Content == nil {
		return ToolResult{}, ErrTransport
	}
	if _, ok := optionalJSONObject(result.StructuredContent); !ok {
		return ToolResult{}, ErrTransport
	}
	resultMeta, ok := optionalJSONObject(result.Meta)
	if !ok {
		return ToolResult{}, ErrTransport
	}
	content := make([]ToolContent, 0, len(result.Content))
	for _, part := range result.Content {
		annotations, ok := optionalJSONObject(part.Annotations)
		if !ok {
			return ToolResult{}, ErrTransport
		}
		meta, ok := optionalJSONObject(part.Meta)
		if !ok {
			return ToolResult{}, ErrTransport
		}
		hasResourceLinkFields := part.URI != nil || part.Name != nil || part.Title != nil || part.Description != nil || part.Size != nil || part.Icons != nil
		switch part.Type {
		case "text":
			if part.Text == nil || part.Data != nil || part.MimeType != nil || part.Resource != nil || hasResourceLinkFields {
				return ToolResult{}, ErrTransport
			}
			content = append(content, ToolContent{Type: part.Type, Text: *part.Text, Annotations: annotations, Meta: meta})
		case "image", "audio":
			if part.Text != nil || part.Data == nil || part.MimeType == nil || *part.MimeType == "" || part.Resource != nil || hasResourceLinkFields {
				return ToolResult{}, ErrTransport
			}
			if _, err := base64.StdEncoding.DecodeString(*part.Data); err != nil {
				return ToolResult{}, ErrTransport
			}
			content = append(content, ToolContent{Type: part.Type, Data: *part.Data, MimeType: *part.MimeType, Annotations: annotations, Meta: meta})
		case "resource":
			if part.Text != nil || part.Data != nil || part.MimeType != nil || hasResourceLinkFields {
				return ToolResult{}, ErrTransport
			}
			resource, ok := decodeResourceContents(part.Resource)
			if !ok {
				return ToolResult{}, ErrTransport
			}
			content = append(content, ToolContent{Type: part.Type, Resource: resource, Annotations: annotations, Meta: meta})
		case "resource_link":
			if part.Text != nil || part.Data != nil || part.Resource != nil || part.URI == nil || *part.URI == "" || part.Name == nil || *part.Name == "" {
				return ToolResult{}, ErrTransport
			}
			if part.Size != nil && *part.Size < 0 {
				return ToolResult{}, ErrTransport
			}
			icons, ok := decodeResourceIcons(part.Icons)
			if !ok {
				return ToolResult{}, ErrTransport
			}
			content = append(content, ToolContent{
				Type:        part.Type,
				URI:         *part.URI,
				Name:        *part.Name,
				Title:       ptr.Value(part.Title),
				Description: ptr.Value(part.Description),
				MimeType:    ptr.Value(part.MimeType),
				Size:        ptr.Clone(part.Size),
				Icons:       icons,
				Annotations: annotations,
				Meta:        meta,
			})
		default:
			return ToolResult{}, ErrTransport
		}
	}
	return ToolResult{Content: content, StructuredContent: result.StructuredContent, IsError: result.IsError, Meta: resultMeta}, nil
}

func (c ToolContent) MarshalJSON() ([]byte, error) {
	switch c.Type {
	case "text":
		return json.Marshal(struct {
			Type        string          `json:"type"`
			Text        string          `json:"text"`
			Annotations json.RawMessage `json:"annotations,omitempty"`
			Meta        json.RawMessage `json:"_meta,omitempty"`
		}{c.Type, c.Text, c.Annotations, c.Meta})
	case "resource":
		return json.Marshal(struct {
			Type        string            `json:"type"`
			Resource    *ResourceContents `json:"resource"`
			Annotations json.RawMessage   `json:"annotations,omitempty"`
			Meta        json.RawMessage   `json:"_meta,omitempty"`
		}{c.Type, c.Resource, c.Annotations, c.Meta})
	case "resource_link":
		return json.Marshal(struct {
			Type        string          `json:"type"`
			URI         string          `json:"uri"`
			Name        string          `json:"name"`
			Title       string          `json:"title,omitempty"`
			Description string          `json:"description,omitempty"`
			MimeType    string          `json:"mimeType,omitempty"`
			Size        *int64          `json:"size,omitempty"`
			Icons       []ResourceIcon  `json:"icons,omitempty"`
			Annotations json.RawMessage `json:"annotations,omitempty"`
			Meta        json.RawMessage `json:"_meta,omitempty"`
		}{
			Type:        c.Type,
			URI:         c.URI,
			Name:        c.Name,
			Title:       c.Title,
			Description: c.Description,
			MimeType:    c.MimeType,
			Size:        c.Size,
			Icons:       c.Icons,
			Annotations: c.Annotations,
			Meta:        c.Meta,
		})
	default:
		return json.Marshal(struct {
			Type        string          `json:"type"`
			Data        string          `json:"data"`
			MimeType    string          `json:"mimeType"`
			Annotations json.RawMessage `json:"annotations,omitempty"`
			Meta        json.RawMessage `json:"_meta,omitempty"`
		}{c.Type, c.Data, c.MimeType, c.Annotations, c.Meta})
	}
}
