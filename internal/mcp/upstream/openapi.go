package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/mcp/messages"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
	"golang.org/x/net/http/httpguts"
)

var _ Upstream = (*openAPITransport)(nil)

type openAPITransport struct {
	policy   *egress.Policy
	client   *http.Client
	endpoint string
	token    string
	protocol string
	binding  *routing.MCPOpenAPIBinding
	opsByKey map[string]routing.MCPOpenAPIOperation
}

func dialOpenAPI(policy *egress.Policy, endpoint string, credential []byte, opts TransportOptions) (*openAPITransport, error) {
	if policy == nil || opts.OpenAPI == nil || !opts.OpenAPI.Valid() {
		return nil, ErrTransport
	}
	u, err := policy.ValidateEndpoint(endpoint)
	if err != nil || u.RawQuery != "" || u.ForceQuery {
		return nil, ErrTransport
	}
	binding := opts.OpenAPI.Clone()
	opsByKey := make(map[string]routing.MCPOpenAPIOperation, len(binding.Operations))
	for _, op := range binding.Operations {
		opsByKey[op.ToolName] = op
	}
	client := policy.Client(opts.Timeout)
	client.Timeout = opts.Timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &openAPITransport{
		policy:   policy,
		client:   client,
		endpoint: strings.TrimRight(u.String(), "/"),
		token:    string(credential),
		protocol: messages.SupportedProtocols()[0],
		binding:  binding,
		opsByKey: opsByKey,
	}, nil
}

func (c *openAPITransport) Protocol() string { return c.protocol }

func (c *openAPITransport) Capabilities() Capabilities {
	return Capabilities{Tools: true}
}

func (c *openAPITransport) ListChanged() bool { return false }

func (c *openAPITransport) Close(_ context.Context) {
	if c.client != nil {
		c.client.CloseIdleConnections()
	}
}

func (c *openAPITransport) ListTools(_ context.Context, cursor string) (ToolList, error) {
	if cursor != "" {
		return ToolList{}, ErrTransport
	}
	tools := make([]ListedTool, len(c.binding.Operations))
	for i, op := range c.binding.Operations {
		tools[i] = ListedTool{
			Name:        op.ToolName,
			Description: op.Description,
			InputSchema: slices.Clone(op.InputSchema),
		}
	}
	return ToolList{Tools: tools}, nil
}

func (c *openAPITransport) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error) {
	op, ok := c.opsByKey[name]
	if !ok {
		return ToolResult{}, &RPCError{Code: -32602, Message: "Unknown tool " + name}
	}
	args := map[string]any{}
	trimmed := bytes.TrimSpace(arguments)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := oif.DecodeStrictUseNumber(trimmed, &args); err != nil {
			return ToolResult{}, &RPCError{Code: -32602, Message: "Tool arguments must be a JSON object."}
		}
	}

	targetURL, headers, consumed, err := c.buildRequestTarget(op, args)
	if err != nil {
		return ToolResult{}, err
	}
	if _, err := c.policy.ValidateEndpoint(targetURL); err != nil {
		return ToolResult{}, ErrTransport
	}

	bodyReader, contentType, err := buildRequestBody(op, args, consumed)
	if err != nil {
		return ToolResult{}, err
	}

	req, err := http.NewRequestWithContext(ctx, op.Method, targetURL, bodyReader)
	if err != nil {
		return ToolResult{}, ErrTransport
	}
	req.Header.Set("Accept", "application/json, text/plain;q=0.9, */*;q=0.8")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Always enforce the configured credential/OAuth bearer token so parameter headers cannot override auth.
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return ToolResult{}, ErrTransport
	}
	defer func() { _ = resp.Body.Close() }()

	reader := &io.LimitedReader{R: resp.Body, N: (1 << 20) + 1}
	raw, err := io.ReadAll(reader)
	if err != nil || len(raw) > 1<<20 {
		return ToolResult{}, ErrTransport
	}

	if c.token != "" {
		var document any
		if bytes.Contains(raw, []byte(c.token)) || json.Unmarshal(raw, &document) == nil && reflectsCredential(document, c.token) {
			return ToolResult{}, ErrTransport
		}
	}
	isError := resp.StatusCode < 200 || resp.StatusCode >= 300
	text := string(raw)
	if text == "" {
		text = fmt.Sprintf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	result := ToolResult{
		Content: []ToolContent{{Type: "text", Text: text}},
		IsError: isError,
	}
	trimmedResp := bytes.TrimSpace(raw)
	if len(trimmedResp) > 0 && trimmedResp[0] == '{' && json.Valid(trimmedResp) {
		result.StructuredContent = bytes.Clone(trimmedResp)
	}
	return result, nil
}

func (c *openAPITransport) buildRequestTarget(op routing.MCPOpenAPIOperation, args map[string]any) (string, map[string]string, map[string]bool, error) {
	resolvedPath := op.Path
	query := url.Values{}
	headers := map[string]string{}
	consumed := map[string]bool{}

	for _, p := range op.Parameters {
		consumed[p.PropertyName] = true
		val, present := args[p.PropertyName]
		if !present || val == nil {
			if p.Required {
				return "", nil, nil, &RPCError{Code: -32602, Message: fmt.Sprintf("Missing required %s parameter %q.", p.In, p.Name)}
			}
			continue
		}
		switch p.In {
		case "path":
			str := stringifyScalar(val)
			resolvedPath = strings.ReplaceAll(resolvedPath, "{"+p.Name+"}", url.PathEscape(str))
		case "query":
			appendQueryValue(query, p.Name, val)
		case "header":
			str := stringifyScalar(val)
			if !routing.ValidOpenAPIHeader(p.Name) || !httpguts.ValidHeaderFieldValue(str) {
				return "", nil, nil, &RPCError{Code: -32602, Message: "Invalid header parameter."}
			}
			headers[p.Name] = str
		}
	}

	if !strings.HasPrefix(resolvedPath, "/") {
		resolvedPath = "/" + resolvedPath
	}
	fullURL := c.endpoint + resolvedPath
	if encodedQuery := query.Encode(); encodedQuery != "" {
		if strings.Contains(fullURL, "?") {
			fullURL += "&" + encodedQuery
		} else {
			fullURL += "?" + encodedQuery
		}
	}
	return fullURL, headers, consumed, nil
}

func buildRequestBody(op routing.MCPOpenAPIOperation, args map[string]any, consumed map[string]bool) (io.Reader, string, error) {
	if op.BodyMediaType == "" {
		return nil, "", nil
	}
	var payload any
	if op.BodyIsRoot {
		bodyObj := map[string]any{}
		for k, v := range args {
			if !consumed[k] {
				bodyObj[k] = v
			}
		}
		payload = bodyObj
	} else if op.BodyProperty != "" {
		val, ok := args[op.BodyProperty]
		if !ok || val == nil {
			return nil, "", nil
		}
		payload = val
	} else {
		return nil, "", nil
	}

	switch op.BodyMediaType {
	case "application/x-www-form-urlencoded":
		form := url.Values{}
		if obj, ok := payload.(map[string]any); ok {
			for k, v := range obj {
				appendQueryValue(form, k, v)
			}
		}
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", nil
	case "text/plain":
		return strings.NewReader(stringifyScalar(payload)), "text/plain", nil
	default:
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, "", &RPCError{Code: -32602, Message: "Failed to encode request body."}
		}
		return bytes.NewReader(encoded), op.BodyMediaType, nil
	}
}

func appendQueryValue(q url.Values, name string, val any) {
	switch x := val.(type) {
	case []any:
		for _, item := range x {
			q.Add(name, stringifyScalar(item))
		}
	default:
		q.Add(name, stringifyScalar(val))
	}
}

func stringifyScalar(val any) string {
	switch x := val.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	default:
		encoded, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(encoded)
	}
}

func openAPIMethodNotSupported() error {
	return &RPCError{Code: -32601, Message: "Method not supported for OpenAPI transport."}
}

func (c *openAPITransport) ListResources(context.Context, string) (ResourceList, error) {
	return ResourceList{}, openAPIMethodNotSupported()
}

func (c *openAPITransport) ListResourceTemplates(context.Context, string) (ResourceTemplateList, error) {
	return ResourceTemplateList{}, openAPIMethodNotSupported()
}

func (c *openAPITransport) ReadResource(context.Context, string) (ReadResourceResult, error) {
	return ReadResourceResult{}, openAPIMethodNotSupported()
}

func (c *openAPITransport) ListPrompts(context.Context, string) (PromptList, error) {
	return PromptList{}, openAPIMethodNotSupported()
}

func (c *openAPITransport) GetPrompt(context.Context, string, map[string]string) (GetPromptResult, error) {
	return GetPromptResult{}, openAPIMethodNotSupported()
}
