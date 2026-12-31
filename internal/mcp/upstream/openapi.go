package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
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
	binding  *routing.CompiledMCPOpenAPIBinding
}

func dialOpenAPI(policy *egress.Policy, endpoint string, credential []byte, opts TransportOptions) (*openAPITransport, error) {
	if policy == nil {
		return nil, ErrTransport
	}
	binding := opts.CompiledOpenAPI
	if binding != nil {
		if binding.OperationCount() == 0 {
			return nil, ErrTransport
		}
	} else {
		if opts.OpenAPI == nil {
			return nil, ErrTransport
		}
		var err error
		binding, err = opts.OpenAPI.Compile()
		if err != nil {
			return nil, ErrTransport
		}
	}
	u, err := policy.ValidateEndpoint(endpoint)
	if err != nil || u.RawQuery != "" || u.ForceQuery {
		return nil, ErrTransport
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
	tools := make([]ListedTool, 0, c.binding.OperationCount())
	for op := range c.binding.Operations() {
		tools = append(tools, ListedTool{
			Name:        op.ToolName(),
			Description: op.Description(),
			InputSchema: op.InputSchema(),
		})
	}
	return ToolList{Tools: tools}, nil
}

func (c *openAPITransport) CallTool(ctx context.Context, name string, arguments json.RawMessage) (ToolResult, error) {
	op, ok := c.binding.LookupOperation(name)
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

	req, err := http.NewRequestWithContext(ctx, op.Method(), targetURL, bodyReader)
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

func (c *openAPITransport) buildRequestTarget(op routing.CompiledMCPOpenAPIOperation, args map[string]any) (string, map[string]string, map[string]bool, error) {
	resolvedPath := op.Path()
	query := url.Values{}
	headers := map[string]string{}
	consumed := map[string]bool{}

	for p := range op.ParametersSeq() {
		propName := p.PropertyName()
		paramName := p.Name()
		paramIn := p.In()
		consumed[propName] = true
		val, present := args[propName]
		if !present || val == nil {
			if p.Required() {
				return "", nil, nil, &RPCError{Code: -32602, Message: fmt.Sprintf("Missing required %s parameter %q.", paramIn, paramName)}
			}
			continue
		}
		style, explode := p.EffectiveStyle()
		switch paramIn {
		case "path":
			str, err := serializePathParameter(paramName, style, explode, val)
			if err != nil {
				return "", nil, nil, err
			}
			resolvedPath = strings.ReplaceAll(resolvedPath, "{"+paramName+"}", str)
		case "query":
			appendQueryValue(query, paramName, style, explode, val)
		case "header":
			str := serializeHeaderParameter(style, explode, val)
			if !routing.ValidOpenAPIHeader(paramName) || !httpguts.ValidHeaderFieldValue(str) {
				return "", nil, nil, &RPCError{Code: -32602, Message: "Invalid header parameter."}
			}
			headers[paramName] = str
		}
	}

	if !strings.HasPrefix(resolvedPath, "/") {
		resolvedPath = "/" + resolvedPath
	}
	if !validResolvedPath(resolvedPath) {
		return "", nil, nil, &RPCError{Code: -32602, Message: "Invalid path parameter."}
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

func buildRequestBody(op routing.CompiledMCPOpenAPIOperation, args map[string]any, consumed map[string]bool) (io.Reader, string, error) {
	bodyMediaType := op.BodyMediaType()
	if bodyMediaType == "" {
		return nil, "", nil
	}
	var payload any
	if op.BodyIsRoot() {
		bodyObj := map[string]any{}
		for k, v := range args {
			if !consumed[k] {
				bodyObj[k] = v
			}
		}
		payload = bodyObj
	} else if bodyProperty := op.BodyProperty(); bodyProperty != "" {
		val, ok := args[bodyProperty]
		if !ok || val == nil {
			return nil, "", nil
		}
		payload = val
	} else {
		return nil, "", nil
	}

	mediaType, _, err := mime.ParseMediaType(bodyMediaType)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(bodyMediaType))
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		form := url.Values{}
		if obj, ok := payload.(map[string]any); ok {
			for _, k := range slices.Sorted(maps.Keys(obj)) {
				// Exploding a map would drop its key and collide with sibling fields.
				if nested, ok := obj[k].(map[string]any); ok {
					form.Add(k, stringifyScalar(nested))
					continue
				}
				appendQueryValue(form, k, "form", true, obj[k])
			}
		}
		return strings.NewReader(form.Encode()), bodyMediaType, nil
	case "text/plain":
		return strings.NewReader(stringifyScalar(payload)), bodyMediaType, nil
	default:
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, "", &RPCError{Code: -32602, Message: "Failed to encode request body."}
		}
		return bytes.NewReader(encoded), bodyMediaType, nil
	}
}

func escapePathToken(raw string) (string, error) {
	if raw == "." || raw == ".." || strings.Contains(raw, "..") || strings.ContainsAny(raw, "\\\x00") || strings.Contains(strings.ToLower(raw), "%2e%2e") {
		return "", &RPCError{Code: -32602, Message: "Invalid path parameter."}
	}
	return url.PathEscape(raw), nil
}

func validResolvedPath(p string) bool {
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "?#\\") || strings.Contains(p, "..") {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func serializePathParameter(name, style string, explode bool, val any) (string, error) {
	switch style {
	case "simple":
		switch x := val.(type) {
		case []any:
			parts := make([]string, len(x))
			for i, item := range x {
				escaped, err := escapePathToken(stringifyScalar(item))
				if err != nil {
					return "", err
				}
				parts[i] = escaped
			}
			return strings.Join(parts, ","), nil
		case map[string]any:
			keys := slices.Sorted(maps.Keys(x))
			if explode {
				parts := make([]string, len(keys))
				for i, k := range keys {
					ek, err := escapePathToken(k)
					if err != nil {
						return "", err
					}
					ev, err := escapePathToken(stringifyScalar(x[k]))
					if err != nil {
						return "", err
					}
					parts[i] = ek + "=" + ev
				}
				return strings.Join(parts, ","), nil
			}
			parts := make([]string, 0, len(keys)*2)
			for _, k := range keys {
				ek, err := escapePathToken(k)
				if err != nil {
					return "", err
				}
				ev, err := escapePathToken(stringifyScalar(x[k]))
				if err != nil {
					return "", err
				}
				parts = append(parts, ek, ev)
			}
			return strings.Join(parts, ","), nil
		default:
			return escapePathToken(stringifyScalar(val))
		}
	case "label":
		switch x := val.(type) {
		case []any:
			if len(x) == 0 {
				return ".", nil
			}
			parts := make([]string, len(x))
			for i, item := range x {
				escaped, err := escapePathToken(stringifyScalar(item))
				if err != nil {
					return "", err
				}
				parts[i] = escaped
			}
			sep := ","
			if explode {
				sep = "."
			}
			return "." + strings.Join(parts, sep), nil
		case map[string]any:
			keys := slices.Sorted(maps.Keys(x))
			if len(keys) == 0 {
				return ".", nil
			}
			if explode {
				parts := make([]string, len(keys))
				for i, k := range keys {
					ek, err := escapePathToken(k)
					if err != nil {
						return "", err
					}
					ev, err := escapePathToken(stringifyScalar(x[k]))
					if err != nil {
						return "", err
					}
					parts[i] = ek + "=" + ev
				}
				return "." + strings.Join(parts, "."), nil
			}
			parts := make([]string, 0, len(keys)*2)
			for _, k := range keys {
				ek, err := escapePathToken(k)
				if err != nil {
					return "", err
				}
				ev, err := escapePathToken(stringifyScalar(x[k]))
				if err != nil {
					return "", err
				}
				parts = append(parts, ek, ev)
			}
			return "." + strings.Join(parts, ","), nil
		default:
			escaped, err := escapePathToken(stringifyScalar(val))
			if err != nil {
				return "", err
			}
			return "." + escaped, nil
		}
	case "matrix":
		escapedName, err := escapePathToken(name)
		if err != nil {
			return "", err
		}
		switch x := val.(type) {
		case []any:
			if len(x) == 0 {
				return ";" + escapedName, nil
			}
			if explode {
				parts := make([]string, len(x))
				for i, item := range x {
					ev, err := escapePathToken(stringifyScalar(item))
					if err != nil {
						return "", err
					}
					parts[i] = ";" + escapedName + "=" + ev
				}
				return strings.Join(parts, ""), nil
			}
			parts := make([]string, len(x))
			for i, item := range x {
				ev, err := escapePathToken(stringifyScalar(item))
				if err != nil {
					return "", err
				}
				parts[i] = ev
			}
			return ";" + escapedName + "=" + strings.Join(parts, ","), nil
		case map[string]any:
			keys := slices.Sorted(maps.Keys(x))
			if len(keys) == 0 {
				return ";" + escapedName, nil
			}
			if explode {
				parts := make([]string, len(keys))
				for i, k := range keys {
					ek, err := escapePathToken(k)
					if err != nil {
						return "", err
					}
					ev, err := escapePathToken(stringifyScalar(x[k]))
					if err != nil {
						return "", err
					}
					parts[i] = ";" + ek + "=" + ev
				}
				return strings.Join(parts, ""), nil
			}
			parts := make([]string, 0, len(keys)*2)
			for _, k := range keys {
				ek, err := escapePathToken(k)
				if err != nil {
					return "", err
				}
				ev, err := escapePathToken(stringifyScalar(x[k]))
				if err != nil {
					return "", err
				}
				parts = append(parts, ek, ev)
			}
			return ";" + escapedName + "=" + strings.Join(parts, ","), nil
		default:
			escaped, err := escapePathToken(stringifyScalar(val))
			if err != nil {
				return "", err
			}
			if escaped == "" {
				return ";" + escapedName, nil
			}
			return ";" + escapedName + "=" + escaped, nil
		}
	default:
		return "", &RPCError{Code: -32602, Message: "Unsupported path parameter style."}
	}
}

func serializeHeaderParameter(_ string, explode bool, val any) string {
	switch x := val.(type) {
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = stringifyScalar(item)
		}
		return strings.Join(parts, ",")
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		if explode {
			parts := make([]string, len(keys))
			for i, k := range keys {
				parts[i] = k + "=" + stringifyScalar(x[k])
			}
			return strings.Join(parts, ",")
		}
		parts := make([]string, 0, len(keys)*2)
		for _, k := range keys {
			parts = append(parts, k, stringifyScalar(x[k]))
		}
		return strings.Join(parts, ",")
	default:
		return stringifyScalar(val)
	}
}

func appendQueryValue(q url.Values, name, style string, explode bool, val any) {
	if style == "deepObject" {
		appendDeepObjectQuery(q, name, val)
		return
	}
	sep := ","
	switch style {
	case "spaceDelimited":
		sep = " "
	case "pipeDelimited":
		sep = "|"
	}
	switch x := val.(type) {
	case []any:
		if explode {
			for _, item := range x {
				q.Add(name, stringifyScalar(item))
			}
			return
		}
		parts := make([]string, len(x))
		for i, item := range x {
			parts[i] = stringifyScalar(item)
		}
		q.Add(name, strings.Join(parts, sep))
	case map[string]any:
		keys := slices.Sorted(maps.Keys(x))
		if explode {
			for _, k := range keys {
				q.Add(k, stringifyScalar(x[k]))
			}
			return
		}
		parts := make([]string, 0, len(keys)*2)
		for _, k := range keys {
			parts = append(parts, k, stringifyScalar(x[k]))
		}
		q.Add(name, strings.Join(parts, sep))
	default:
		q.Add(name, stringifyScalar(val))
	}
}

func appendDeepObjectQuery(q url.Values, prefix string, val any) {
	switch x := val.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			appendDeepObjectQuery(q, prefix+"["+k+"]", x[k])
		}
	case []any:
		for _, item := range x {
			q.Add(prefix, stringifyScalar(item))
		}
	default:
		q.Add(prefix, stringifyScalar(val))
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
