package upstream

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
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

const (
	defaultMaxPooledClients = 16
	defaultDeleteWorkers    = 8
	defaultDeleteQueueSize  = 256
)

type Dial func(context.Context, string, []byte, TransportOptions) (Upstream, error)

type dialerConfig struct {
	log             *slog.Logger
	maxClients      int
	deleteWorkers   int
	deleteQueueSize int
}

// Dialer pools outbound HTTP clients per response-header timeout and runs
// Streamable HTTP session DELETE teardowns on a bounded asynchronous worker pool.
type Dialer struct {
	policy      *egress.Policy
	executables ExecutableStarter
	maxClients  int

	mu      sync.Mutex
	clients map[time.Duration]*http.Client
	closed  bool

	teardown *deletePool
}

// NewPooledDialer creates a Dialer whose HTTP clients are pooled by timeout and
// whose session DELETE teardowns run asynchronously. Call Close on process exit
// to drain in-flight DELETE requests and close idle connections.
func NewPooledDialer(policy *egress.Policy, executables ExecutableStarter, log *slog.Logger) *Dialer {
	return newDialer(policy, executables, dialerConfig{
		log:             log,
		maxClients:      defaultMaxPooledClients,
		deleteWorkers:   defaultDeleteWorkers,
		deleteQueueSize: defaultDeleteQueueSize,
	})
}

func newDialer(policy *egress.Policy, executables ExecutableStarter, cfg dialerConfig) *Dialer {
	maxClients := cfg.maxClients
	if maxClients <= 0 {
		maxClients = defaultMaxPooledClients
	}
	return &Dialer{
		policy:      policy,
		executables: executables,
		maxClients:  maxClients,
		clients:     make(map[time.Duration]*http.Client),
		teardown:    newDeletePool(cfg.deleteWorkers, cfg.deleteQueueSize, cfg.log),
	}
}

func NewDialer(policy *egress.Policy, executables ExecutableStarter) Dial {
	return NewPooledDialer(policy, executables, nil).Dial
}

func (d *Dialer) httpClient(timeout time.Duration) (*http.Client, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if client, ok := d.clients[timeout]; ok {
		return client, true
	}
	if d.closed || len(d.clients) >= d.maxClients {
		return d.policy.Client(timeout), false
	}
	client := d.policy.Client(timeout)
	d.clients[timeout] = client
	return client, true
}

func (d *Dialer) Dial(ctx context.Context, endpoint string, credential []byte, opts TransportOptions) (Upstream, error) {
	if opts.ClientName == "" || opts.Timeout <= 0 {
		return nil, ErrTransport
	}
	if opts.Transport == routing.MCPStdio {
		return dialStdio(ctx, d.executables, opts)
	}
	if d.policy == nil {
		return nil, ErrTransport
	}
	u, err := d.policy.ValidateEndpoint(endpoint)
	if err != nil {
		return nil, ErrTransport
	}
	if opts.Transport.OrDefault() != routing.MCPStreamableHTTP {
		return nil, ErrTransport
	}
	client, shared := d.httpClient(opts.Timeout)
	var teardown *deletePool
	if shared {
		teardown = d.teardown
	}
	c := &transport{wire: &httpConnection{
		client:   client,
		endpoint: u.String(),
		token:    string(credential),
		shared:   shared,
		teardown: teardown,
	}}
	return finishTransport(ctx, c, opts)
}

// Drain waits for all currently queued and in-flight asynchronous DELETE
// requests to finish or until ctx is canceled.
func (d *Dialer) Drain(ctx context.Context) error {
	if d == nil || d.teardown == nil {
		return nil
	}
	return d.teardown.drain(ctx)
}

// Close stops accepting new asynchronous DELETE tasks, drains in-flight
// teardowns until ctx expires, and closes idle connections on all pooled
// HTTP clients.
func (d *Dialer) Close(ctx context.Context) error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	d.closed = true
	clients := make([]*http.Client, 0, len(d.clients))
	for _, c := range d.clients {
		clients = append(clients, c)
	}
	clear(d.clients)
	d.mu.Unlock()

	var err error
	if d.teardown != nil {
		err = d.teardown.close(ctx)
	}
	for _, c := range clients {
		c.CloseIdleConnections()
	}
	return err
}

// DroppedDeletes returns the number of asynchronous DELETE teardowns dropped
// because the teardown queue was full or closed.
func (d *Dialer) DroppedDeletes() uint64 {
	if d == nil || d.teardown == nil {
		return 0
	}
	return d.teardown.dropped.Load()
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

type Capabilities struct {
	Tools     bool
	Resources bool
	Prompts   bool
}

type Resource struct {
	URI         string          `json:"uri"`
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	MimeType    string          `json:"mimeType,omitempty"`
	Size        *int64          `json:"size,omitempty"`
	Icons       []ResourceIcon  `json:"icons,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Meta        json.RawMessage `json:"_meta,omitempty"`
}

type ResourceList struct {
	Resources  []Resource `json:"resources"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

type ResourceTemplate struct {
	URITemplate string          `json:"uriTemplate"`
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	MimeType    string          `json:"mimeType,omitempty"`
	Icons       []ResourceIcon  `json:"icons,omitempty"`
	Annotations json.RawMessage `json:"annotations,omitempty"`
	Meta        json.RawMessage `json:"_meta,omitempty"`
}

type ResourceTemplateList struct {
	ResourceTemplates []ResourceTemplate `json:"resourceTemplates"`
	NextCursor        string             `json:"nextCursor,omitempty"`
}

type ReadResourceResult struct {
	Contents []ResourceContents `json:"contents"`
	Meta     json.RawMessage    `json:"_meta,omitempty"`
}

type PromptArgument struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type Prompt struct {
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	Description string           `json:"description,omitempty"`
	Arguments   []PromptArgument `json:"arguments,omitempty"`
	Icons       []ResourceIcon   `json:"icons,omitempty"`
	Meta        json.RawMessage  `json:"_meta,omitempty"`
}

type PromptList struct {
	Prompts    []Prompt `json:"prompts"`
	NextCursor string   `json:"nextCursor,omitempty"`
}

type PromptMessage struct {
	Role    string      `json:"role"`
	Content ToolContent `json:"content"`
}

type GetPromptResult struct {
	Description string          `json:"description,omitempty"`
	Messages    []PromptMessage `json:"messages"`
	Meta        json.RawMessage `json:"_meta,omitempty"`
}

type ToolResult struct {
	Content           []ToolContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	Meta              json.RawMessage `json:"_meta,omitempty"`
}

// ReflectsCredential reports whether any decoded JSON payload echoes the stored credential.
func ReflectsCredential(payload any, credential []byte) bool {
	if len(credential) == 0 {
		return false
	}
	token := string(credential)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return true
	}
	if bytes.Contains(encoded, credential) {
		return true
	}
	var decoded any
	return json.Unmarshal(encoded, &decoded) != nil || reflectsCredential(decoded, token)
}

// ReflectsCredential reports whether any decoded content or structured payload echoes the stored credential.
func (r ToolResult) ReflectsCredential(credential []byte) bool {
	return ReflectsCredential(r, credential)
}

// ReflectsCredential reports whether any resource content, including decoded base64 blobs, echoes the stored credential.
func (r ReadResourceResult) ReflectsCredential(credential []byte) bool {
	if ReflectsCredential(r, credential) {
		return true
	}
	if len(credential) == 0 {
		return false
	}
	for _, item := range r.Contents {
		if item.Blob != nil {
			decoded, err := base64.StdEncoding.DecodeString(*item.Blob)
			if err != nil || bytes.Contains(decoded, credential) {
				return true
			}
		}
	}
	return false
}

// ReflectsCredential reports whether any prompt message content echoes the stored credential.
func (r GetPromptResult) ReflectsCredential(credential []byte) bool {
	if ReflectsCredential(r, credential) {
		return true
	}
	if len(credential) == 0 {
		return false
	}
	for _, msg := range r.Messages {
		if msg.Content.Data != "" {
			decoded, err := base64.StdEncoding.DecodeString(msg.Content.Data)
			if err != nil || bytes.Contains(decoded, credential) {
				return true
			}
		}
		if msg.Content.Resource != nil && msg.Content.Resource.Blob != nil {
			decoded, err := base64.StdEncoding.DecodeString(*msg.Content.Resource.Blob)
			if err != nil || bytes.Contains(decoded, credential) {
				return true
			}
		}
	}
	return false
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

type resourceReadParams struct {
	URI string `json:"uri"`
}

type promptGetParams struct {
	Name      string            `json:"name"`
	Arguments map[string]string `json:"arguments,omitempty"`
}

type Upstream interface {
	Protocol() string
	Capabilities() Capabilities
	ListTools(ctx context.Context, cursor string) (ToolList, error)
	CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error)
	ListResources(ctx context.Context, cursor string) (ResourceList, error)
	ListResourceTemplates(ctx context.Context, cursor string) (ResourceTemplateList, error)
	ReadResource(ctx context.Context, uri string) (ReadResourceResult, error)
	ListPrompts(ctx context.Context, cursor string) (PromptList, error)
	GetPrompt(ctx context.Context, name string, arguments map[string]string) (GetPromptResult, error)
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
	wire         connection
	protocol     string
	capabilities Capabilities
	nextID       atomic.Int64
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

func capabilityDeclared(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && trimmed[0] == '{'
}

func finishTransport(ctx context.Context, c *transport, opts TransportOptions) (*transport, error) {
	c.nextID.Store(1)
	var init struct {
		Protocol     string `json:"protocolVersion"`
		Capabilities struct {
			Tools     json.RawMessage `json:"tools"`
			Resources json.RawMessage `json:"resources"`
			Prompts   json.RawMessage `json:"prompts"`
		} `json:"capabilities"`
	}
	requested := messages.SupportedProtocols()[0]
	if err := exchange(ctx, c, 1, "initialize", initializeParams{ProtocolVersion: requested, ClientInfo: clientInfo{Name: opts.ClientName, Version: "1"}}, &init); err != nil || !slices.Contains(messages.SupportedProtocols(), init.Protocol) || len(init.Capabilities.Tools) == 0 || string(init.Capabilities.Tools) == "null" {
		c.Close(ctx)
		return nil, ErrTransport
	}
	c.protocol = init.Protocol
	c.capabilities = Capabilities{
		Tools:     true,
		Resources: capabilityDeclared(init.Capabilities.Resources),
		Prompts:   capabilityDeclared(init.Capabilities.Prompts),
	}
	if err := exchange[json.RawMessage, json.RawMessage](ctx, c, 0, "notifications/initialized", nil, nil); err != nil {
		c.Close(ctx)
		return nil, ErrTransport
	}
	return c, nil
}

func (c *transport) Protocol() string           { return c.protocol }
func (c *transport) Capabilities() Capabilities { return c.capabilities }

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

func (c *transport) ListResources(ctx context.Context, cursor string) (ResourceList, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "resources/list", toolListParams{Cursor: cursor}, &raw); err != nil {
		return ResourceList{}, err
	}
	return decodeResourceList(raw)
}

func (c *transport) ListResourceTemplates(ctx context.Context, cursor string) (ResourceTemplateList, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "resources/templates/list", toolListParams{Cursor: cursor}, &raw); err != nil {
		return ResourceTemplateList{}, err
	}
	return decodeResourceTemplateList(raw)
}

func (c *transport) ReadResource(ctx context.Context, uri string) (ReadResourceResult, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "resources/read", resourceReadParams{URI: uri}, &raw); err != nil {
		return ReadResourceResult{}, err
	}
	return decodeReadResourceResult(raw)
}

func (c *transport) ListPrompts(ctx context.Context, cursor string) (PromptList, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "prompts/list", toolListParams{Cursor: cursor}, &raw); err != nil {
		return PromptList{}, err
	}
	return decodePromptList(raw)
}

func (c *transport) GetPrompt(ctx context.Context, name string, arguments map[string]string) (GetPromptResult, error) {
	var raw json.RawMessage
	if err := exchange(ctx, c, int(c.nextID.Add(1)), "prompts/get", promptGetParams{Name: name, Arguments: arguments}, &raw); err != nil {
		return GetPromptResult{}, err
	}
	return decodeGetPromptResult(raw)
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

func decodeResourceList(raw json.RawMessage) (ResourceList, error) {
	var result struct {
		Resources []struct {
			URI         *string             `json:"uri"`
			Name        *string             `json:"name"`
			Title       *string             `json:"title,omitempty"`
			Description *string             `json:"description,omitempty"`
			MimeType    *string             `json:"mimeType,omitempty"`
			Size        *int64              `json:"size,omitempty"`
			Icons       *[]*rawResourceIcon `json:"icons,omitempty"`
			Annotations json.RawMessage     `json:"annotations,omitempty"`
			Meta        json.RawMessage     `json:"_meta,omitempty"`
		} `json:"resources"`
		NextCursor string          `json:"nextCursor,omitempty"`
		Meta       json.RawMessage `json:"_meta,omitempty"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Resources == nil {
		return ResourceList{}, ErrTransport
	}
	resources := make([]Resource, 0, len(result.Resources))
	for _, item := range result.Resources {
		if item.URI == nil || *item.URI == "" || item.Name == nil || *item.Name == "" {
			return ResourceList{}, ErrTransport
		}
		if item.Size != nil && *item.Size < 0 {
			return ResourceList{}, ErrTransport
		}
		icons, ok := decodeResourceIcons(item.Icons)
		if !ok {
			return ResourceList{}, ErrTransport
		}
		annotations, ok := optionalJSONObject(item.Annotations)
		if !ok {
			return ResourceList{}, ErrTransport
		}
		meta, ok := optionalJSONObject(item.Meta)
		if !ok {
			return ResourceList{}, ErrTransport
		}
		resources = append(resources, Resource{
			URI:         *item.URI,
			Name:        *item.Name,
			Title:       ptr.Value(item.Title),
			Description: ptr.Value(item.Description),
			MimeType:    ptr.Value(item.MimeType),
			Size:        ptr.Clone(item.Size),
			Icons:       icons,
			Annotations: annotations,
			Meta:        meta,
		})
	}
	return ResourceList{Resources: resources, NextCursor: result.NextCursor}, nil
}

func decodeResourceTemplateList(raw json.RawMessage) (ResourceTemplateList, error) {
	var result struct {
		ResourceTemplates []struct {
			URITemplate *string             `json:"uriTemplate"`
			Name        *string             `json:"name"`
			Title       *string             `json:"title,omitempty"`
			Description *string             `json:"description,omitempty"`
			MimeType    *string             `json:"mimeType,omitempty"`
			Icons       *[]*rawResourceIcon `json:"icons,omitempty"`
			Annotations json.RawMessage     `json:"annotations,omitempty"`
			Meta        json.RawMessage     `json:"_meta,omitempty"`
		} `json:"resourceTemplates"`
		NextCursor string          `json:"nextCursor,omitempty"`
		Meta       json.RawMessage `json:"_meta,omitempty"`
	}
	if json.Unmarshal(raw, &result) != nil || result.ResourceTemplates == nil {
		return ResourceTemplateList{}, ErrTransport
	}
	templates := make([]ResourceTemplate, 0, len(result.ResourceTemplates))
	for _, item := range result.ResourceTemplates {
		if item.URITemplate == nil || *item.URITemplate == "" || item.Name == nil || *item.Name == "" {
			return ResourceTemplateList{}, ErrTransport
		}
		icons, ok := decodeResourceIcons(item.Icons)
		if !ok {
			return ResourceTemplateList{}, ErrTransport
		}
		annotations, ok := optionalJSONObject(item.Annotations)
		if !ok {
			return ResourceTemplateList{}, ErrTransport
		}
		meta, ok := optionalJSONObject(item.Meta)
		if !ok {
			return ResourceTemplateList{}, ErrTransport
		}
		templates = append(templates, ResourceTemplate{
			URITemplate: *item.URITemplate,
			Name:        *item.Name,
			Title:       ptr.Value(item.Title),
			Description: ptr.Value(item.Description),
			MimeType:    ptr.Value(item.MimeType),
			Icons:       icons,
			Annotations: annotations,
			Meta:        meta,
		})
	}
	return ResourceTemplateList{ResourceTemplates: templates, NextCursor: result.NextCursor}, nil
}

func decodeReadResourceResult(raw json.RawMessage) (ReadResourceResult, error) {
	var result struct {
		Contents []*rawResourceContents `json:"contents"`
		Meta     json.RawMessage        `json:"_meta,omitempty"`
	}
	if oif.DecodeStrict(raw, &result) != nil || result.Contents == nil {
		return ReadResourceResult{}, ErrTransport
	}
	meta, ok := optionalJSONObject(result.Meta)
	if !ok {
		return ReadResourceResult{}, ErrTransport
	}
	contents := make([]ResourceContents, 0, len(result.Contents))
	for _, item := range result.Contents {
		decoded, valid := decodeResourceContents(item)
		if !valid {
			return ReadResourceResult{}, ErrTransport
		}
		contents = append(contents, *decoded)
	}
	return ReadResourceResult{Contents: contents, Meta: meta}, nil
}

func decodePromptList(raw json.RawMessage) (PromptList, error) {
	var result struct {
		Prompts []struct {
			Name        *string `json:"name"`
			Title       *string `json:"title,omitempty"`
			Description *string `json:"description,omitempty"`
			Arguments   []struct {
				Name        *string `json:"name"`
				Title       *string `json:"title,omitempty"`
				Description *string `json:"description,omitempty"`
				Required    bool    `json:"required,omitempty"`
			} `json:"arguments,omitempty"`
			Icons *[]*rawResourceIcon `json:"icons,omitempty"`
			Meta  json.RawMessage     `json:"_meta,omitempty"`
		} `json:"prompts"`
		NextCursor string          `json:"nextCursor,omitempty"`
		Meta       json.RawMessage `json:"_meta,omitempty"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Prompts == nil {
		return PromptList{}, ErrTransport
	}
	prompts := make([]Prompt, 0, len(result.Prompts))
	for _, item := range result.Prompts {
		if item.Name == nil || *item.Name == "" {
			return PromptList{}, ErrTransport
		}
		icons, ok := decodeResourceIcons(item.Icons)
		if !ok {
			return PromptList{}, ErrTransport
		}
		meta, ok := optionalJSONObject(item.Meta)
		if !ok {
			return PromptList{}, ErrTransport
		}
		var args []PromptArgument
		if len(item.Arguments) > 0 {
			args = make([]PromptArgument, 0, len(item.Arguments))
			for _, arg := range item.Arguments {
				if arg.Name == nil || *arg.Name == "" {
					return PromptList{}, ErrTransport
				}
				args = append(args, PromptArgument{
					Name:        *arg.Name,
					Title:       ptr.Value(arg.Title),
					Description: ptr.Value(arg.Description),
					Required:    arg.Required,
				})
			}
		}
		prompts = append(prompts, Prompt{
			Name:        *item.Name,
			Title:       ptr.Value(item.Title),
			Description: ptr.Value(item.Description),
			Arguments:   args,
			Icons:       icons,
			Meta:        meta,
		})
	}
	return PromptList{Prompts: prompts, NextCursor: result.NextCursor}, nil
}

func decodeGetPromptResult(raw json.RawMessage) (GetPromptResult, error) {
	var result struct {
		Description *string `json:"description,omitempty"`
		Messages    []struct {
			Role    *string         `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Meta json.RawMessage `json:"_meta,omitempty"`
	}
	if oif.DecodeStrict(raw, &result) != nil || result.Messages == nil {
		return GetPromptResult{}, ErrTransport
	}
	meta, ok := optionalJSONObject(result.Meta)
	if !ok {
		return GetPromptResult{}, ErrTransport
	}
	msgs := make([]PromptMessage, 0, len(result.Messages))
	for _, item := range result.Messages {
		if item.Role == nil || (*item.Role != "user" && *item.Role != "assistant") || len(bytes.TrimSpace(item.Content)) == 0 {
			return GetPromptResult{}, ErrTransport
		}
		wrapped, err := json.Marshal(struct {
			Content []json.RawMessage `json:"content"`
		}{Content: []json.RawMessage{item.Content}})
		if err != nil {
			return GetPromptResult{}, ErrTransport
		}
		decoded, err := decodeToolResult(wrapped)
		if err != nil || len(decoded.Content) != 1 {
			return GetPromptResult{}, ErrTransport
		}
		msgs = append(msgs, PromptMessage{Role: *item.Role, Content: decoded.Content[0]})
	}
	return GetPromptResult{Description: ptr.Value(result.Description), Messages: msgs, Meta: meta}, nil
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
