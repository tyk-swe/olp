// Package management provides contract-derived operations and a bounded HTTP
// client for OLP's management API. The server remains the authority for scopes,
// project access, validation, ETags and mutation audit.
package management

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
)

type Parameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
	Type     string `json:"type"`
}

type Operation struct {
	Name            string            `json:"name"`
	Group           string            `json:"group"`
	Method          string            `json:"method"`
	ReadOnly        bool              `json:"read_only"`
	Path            string            `json:"path"`
	Description     string            `json:"description"`
	Scopes          [][]string        `json:"scopes"`
	Parameters      []Parameter       `json:"parameters"`
	BodyRequired    bool              `json:"body_required"`
	InputSchema     json.RawMessage   `json:"input_schema"`
	ResponseHeaders map[string]string `json:"response_headers"`
}

type parsedRegistry struct {
	operations []Operation
	byName     map[string]Operation
}

type operationRegistry struct {
	once   sync.Once
	parse  func() parsedRegistry
	parsed parsedRegistry
}

var cachedRegistry = operationRegistry{
	parse: func() parsedRegistry {
		return deriveRegistry(Document)
	},
}

var safeResponseHeaders = map[string]string{
	"etag":                     "etag",
	"olp-previous-parent-etag": "previous_parent_etag",
	"olp-parent-etag":          "parent_etag",
}

func deriveRegistry(raw []byte) parsedRegistry {
	ops, err := operationsFromDocument(raw)
	if err != nil {
		panic(fmt.Sprintf("derive management operations: %v", err))
	}
	byName := make(map[string]Operation, len(ops))
	for _, op := range ops {
		if _, exists := byName[op.Name]; !exists {
			byName[op.Name] = op
		}
	}
	return parsedRegistry{operations: ops, byName: byName}
}

type openAPIDoc struct {
	Security   []map[string][]string                 `json:"security"`
	Paths      map[string]openAPIPathItem            `json:"paths"`
	Components map[string]map[string]json.RawMessage `json:"components"`
}

type openAPIPathItem struct {
	Parameters []json.RawMessage `json:"parameters"`
	Get        *openAPIOperation `json:"get"`
	Post       *openAPIOperation `json:"post"`
	Put        *openAPIOperation `json:"put"`
	Patch      *openAPIOperation `json:"patch"`
	Delete     *openAPIOperation `json:"delete"`
}

type openAPIOperation struct {
	OperationID string                     `json:"operationId"`
	Tags        []string                   `json:"tags"`
	Summary     *string                    `json:"summary"`
	Description *string                    `json:"description"`
	Security    []map[string][]string      `json:"security"`
	Parameters  []json.RawMessage          `json:"parameters"`
	RequestBody json.RawMessage            `json:"requestBody"`
	Responses   map[string]json.RawMessage `json:"responses"`
	ReadOnly    json.RawMessage            `json:"x-olp-read-only"`
}

type openAPIParameter struct {
	Name          string          `json:"name"`
	In            string          `json:"in"`
	Required      bool            `json:"required"`
	Description   string          `json:"description"`
	Style         string          `json:"style"`
	Explode       *bool           `json:"explode"`
	AllowReserved bool            `json:"allowReserved"`
	Content       json.RawMessage `json:"content"`
	Schema        json.RawMessage `json:"schema"`
}

type openAPIRequestBody struct {
	Required bool `json:"required"`
	Content  map[string]struct {
		Schema json.RawMessage `json:"schema"`
	} `json:"content"`
}

type openAPIResponse struct {
	Headers map[string]json.RawMessage `json:"headers"`
	Content map[string]json.RawMessage `json:"content"`
}

func operationsFromDocument(raw []byte) ([]Operation, error) {
	var doc openAPIDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	resolve := func(rawItem json.RawMessage) (json.RawMessage, error) {
		if len(rawItem) == 0 {
			return nil, nil
		}
		var ref struct {
			Ref string `json:"$ref"`
		}
		if err := json.Unmarshal(rawItem, &ref); err != nil || ref.Ref == "" {
			return rawItem, nil
		}
		const prefix = "#/components/"
		if !strings.HasPrefix(ref.Ref, prefix) {
			return nil, fmt.Errorf("external contract reference %s", ref.Ref)
		}
		kind, name, ok := strings.Cut(ref.Ref[len(prefix):], "/")
		if !ok {
			return nil, fmt.Errorf("invalid reference %s", ref.Ref)
		}
		target, exists := doc.Components[kind][name]
		if !exists {
			return nil, fmt.Errorf("missing reference %s", ref.Ref)
		}
		return target, nil
	}
	var operations []Operation
	seen := map[string]struct{}{}
	for path, item := range doc.Paths {
		if path == "/api/v1/mcp" {
			continue
		}
		entries := []struct {
			method string
			op     *openAPIOperation
		}{
			{"get", item.Get},
			{"post", item.Post},
			{"put", item.Put},
			{"patch", item.Patch},
			{"delete", item.Delete},
		}
		for _, entry := range entries {
			if entry.op == nil {
				continue
			}
			op, included, err := buildOperation(path, entry.method, item.Parameters, entry.op, doc.Security, resolve, seen)
			if err != nil {
				return nil, err
			}
			if included {
				operations = append(operations, op)
			}
		}
	}
	slices.SortFunc(operations, func(a, b Operation) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return operations, nil
}

func buildOperation(
	path string,
	method string,
	pathParams []json.RawMessage,
	op *openAPIOperation,
	docSecurity []map[string][]string,
	resolve func(json.RawMessage) (json.RawMessage, error),
	seen map[string]struct{},
) (Operation, bool, error) {
	security := op.Security
	if security == nil {
		security = docSecurity
	}
	var scopes [][]string
	for _, alt := range security {
		if group, ok := alt["managementToken"]; ok {
			scopes = append(scopes, slices.Clone(group))
		}
	}
	if len(scopes) == 0 {
		return Operation{}, false, nil
	}
	readOnly := method == "get"
	if len(op.ReadOnly) > 0 {
		if err := json.Unmarshal(op.ReadOnly, &readOnly); err != nil {
			return Operation{}, false, fmt.Errorf("invalid reviewed read-only effect for %s", op.OperationID)
		}
	}
	name := op.OperationID
	if name == "" {
		return Operation{}, false, fmt.Errorf("missing operationId at %s", path)
	}
	if _, dup := seen[name]; dup {
		return Operation{}, false, fmt.Errorf("duplicate operationId %s at %s", name, path)
	}
	seen[name] = struct{}{}

	rawParams := slices.Concat(pathParams, op.Parameters)
	params := make([]openAPIParameter, 0, len(rawParams))
	for _, rawParam := range rawParams {
		resolved, err := resolve(rawParam)
		if err != nil {
			return Operation{}, false, err
		}
		var p openAPIParameter
		if err := json.Unmarshal(resolved, &p); err != nil {
			return Operation{}, false, err
		}
		params = append(params, p)
	}

	properties := map[string]any{}
	var required []string
	for _, loc := range []string{"path", "query"} {
		locProps := map[string]any{}
		var needed []string
		for _, p := range params {
			if p.In != loc {
				continue
			}
			var schema any
			if err := json.Unmarshal(p.Schema, &schema); err != nil {
				return Operation{}, false, err
			}
			locProps[p.Name] = schema
			if p.Required {
				needed = append(needed, p.Name)
			}
		}
		if len(locProps) == 0 {
			continue
		}
		obj := map[string]any{
			"type":                 "object",
			"properties":           locProps,
			"additionalProperties": false,
		}
		if len(needed) > 0 {
			obj["required"] = needed
			required = append(required, loc)
		}
		properties[loc] = obj
	}
	for _, header := range []struct{ name, arg string }{{"If-Match", "if_match"}, {"Idempotency-Key", "idempotency_key"}} {
		idx := slices.IndexFunc(params, func(p openAPIParameter) bool {
			return p.In == "header" && strings.EqualFold(p.Name, header.name)
		})
		if idx < 0 {
			continue
		}
		p := params[idx]
		desc := p.Description
		if desc == "" {
			desc = header.name
		}
		properties[header.arg] = map[string]any{"type": "string", "minLength": 1, "description": desc}
		if p.Required {
			required = append(required, header.arg)
		}
	}

	bodyRequired := false
	if len(op.RequestBody) > 0 {
		resolved, err := resolve(op.RequestBody)
		if err != nil {
			return Operation{}, false, err
		}
		var body openAPIRequestBody
		if err := json.Unmarshal(resolved, &body); err != nil {
			return Operation{}, false, err
		}
		media, ok := body.Content["application/json"]
		if !ok || len(media.Schema) == 0 {
			return Operation{}, false, nil
		}
		var schema any
		if err := json.Unmarshal(media.Schema, &schema); err != nil {
			return Operation{}, false, err
		}
		properties["body"] = schema
		bodyRequired = body.Required
		if bodyRequired {
			required = append(required, "body")
		}
	}

	responseHeaders := map[string]string{"ETag": "etag"}
	for status, rawResp := range op.Responses {
		if len(status) != 3 || status[0] != '2' || status[1] < '0' || status[1] > '9' || status[2] < '0' || status[2] > '9' {
			continue
		}
		resolved, err := resolve(rawResp)
		if err != nil {
			return Operation{}, false, err
		}
		var resp openAPIResponse
		if err := json.Unmarshal(resolved, &resp); err != nil {
			return Operation{}, false, err
		}
		if len(resp.Content) > 0 {
			hasJSON := false
			for mediaType := range resp.Content {
				if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
					hasJSON = true
					break
				}
			}
			if !hasJSON {
				return Operation{}, false, nil
			}
		}
		for headerName := range resp.Headers {
			if mapped, ok := safeResponseHeaders[strings.ToLower(headerName)]; ok {
				responseHeaders[headerName] = mapped
			}
		}
	}

	outParams := make([]Parameter, len(params))
	for i, p := range params {
		typ, err := parameterType(p, resolve)
		if err != nil {
			return Operation{}, false, err
		}
		outParams[i] = Parameter{Name: p.Name, In: p.In, Required: p.Required, Type: typ}
	}

	rootSchema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		rootSchema["required"] = required
	}
	bundled, err := bundleSchema(rootSchema, resolve)
	if err != nil {
		return Operation{}, false, err
	}
	inputSchema, err := json.Marshal(bundled)
	if err != nil {
		return Operation{}, false, err
	}

	group := "management"
	if len(op.Tags) > 0 && op.Tags[0] != "" {
		group = op.Tags[0]
	}
	desc := strings.ReplaceAll(name, "_", " ")
	if op.Summary != nil {
		desc = *op.Summary
	} else if op.Description != nil {
		desc = *op.Description
	}
	return Operation{
		Name:            name,
		Group:           group,
		Method:          strings.ToUpper(method),
		ReadOnly:        readOnly,
		Path:            path,
		Description:     desc,
		Scopes:          scopes,
		Parameters:      outParams,
		BodyRequired:    bodyRequired,
		InputSchema:     inputSchema,
		ResponseHeaders: responseHeaders,
	}, true, nil
}

func parameterType(p openAPIParameter, resolve func(json.RawMessage) (json.RawMessage, error)) (string, error) {
	resolved, err := resolve(p.Schema)
	if err != nil {
		return "", err
	}
	var schema struct {
		Type  any `json:"type"`
		Items struct {
			Type string `json:"type"`
		} `json:"items"`
	}
	if len(resolved) > 0 {
		if err := json.Unmarshal(resolved, &schema); err != nil {
			return "", err
		}
	}
	strType, isStr := schema.Type.(string)
	nullableStr := false
	if arr, ok := schema.Type.([]any); ok && len(arr) == 2 {
		hasStr, hasNull := false, false
		for _, item := range arr {
			if item == "string" {
				hasStr = true
			} else if item == "null" {
				hasNull = true
			}
		}
		nullableStr = hasStr && hasNull
	}
	style := p.Style
	supported := false
	switch p.In {
	case "query":
		repeated := strType == "array" && schema.Items.Type == "string" && (p.Explode == nil || *p.Explode)
		supported = isStr && (strType == "string" || strType == "integer" || strType == "number" || strType == "boolean" || repeated) && (style == "" || style == "form")
	case "path":
		supported = isStr && strType == "string" && p.Required && (style == "" || style == "simple")
	case "header":
		lower := strings.ToLower(p.Name)
		supported = (lower == "if-match" || lower == "idempotency-key") && (strType == "string" || nullableStr) && (style == "" || style == "simple")
	}
	if !supported || len(p.Content) > 0 || p.AllowReserved || (p.Explode != nil && *p.Explode && p.In != "query") {
		return "", fmt.Errorf("unsupported management parameter %s %s", p.In, p.Name)
	}
	if nullableStr {
		return "string", nil
	}
	return strType, nil
}

func bundleSchema(root map[string]any, resolve func(json.RawMessage) (json.RawMessage, error)) (map[string]any, error) {
	defs := map[string]any{}
	var visit func(any) (any, error)
	visit = func(value any) (any, error) {
		switch node := value.(type) {
		case []any:
			out := make([]any, len(node))
			for i, item := range node {
				visited, err := visit(item)
				if err != nil {
					return nil, err
				}
				out[i] = visited
			}
			return out, nil
		case map[string]any:
			if ref, ok := node["$ref"].(string); ok {
				const prefix = "#/components/schemas/"
				if !strings.HasPrefix(ref, prefix) {
					return nil, fmt.Errorf("unsupported schema reference %s", ref)
				}
				name := ref[len(prefix):]
				if _, exists := defs[name]; !exists {
					defs[name] = nil
					rawRef, err := json.Marshal(map[string]string{"$ref": ref})
					if err != nil {
						return nil, err
					}
					targetRaw, err := resolve(rawRef)
					if err != nil {
						return nil, err
					}
					var target any
					if err := json.Unmarshal(targetRaw, &target); err != nil {
						return nil, err
					}
					visited, err := visit(target)
					if err != nil {
						return nil, err
					}
					defs[name] = visited
				}
				copied := maps.Clone(node)
				copied["$ref"] = "#/$defs/" + name
				return copied, nil
			}
			out := make(map[string]any, len(node))
			for k, child := range node {
				visited, err := visit(child)
				if err != nil {
					return nil, err
				}
				out[k] = visited
			}
			return out, nil
		default:
			return value, nil
		}
	}
	visited, err := visit(root)
	if err != nil {
		return nil, err
	}
	result, ok := visited.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected bundled schema type %T", visited)
	}
	if len(defs) > 0 {
		result["$defs"] = defs
	}
	return result, nil
}

func cloneOperation(op Operation) Operation {
	var scopes [][]string
	if op.Scopes != nil {
		scopes = make([][]string, len(op.Scopes))
		for i, group := range op.Scopes {
			scopes[i] = slices.Clone(group)
		}
	}
	return Operation{
		Name:            op.Name,
		Group:           op.Group,
		Method:          op.Method,
		ReadOnly:        op.ReadOnly,
		Path:            op.Path,
		Description:     op.Description,
		Scopes:          scopes,
		Parameters:      slices.Clone(op.Parameters),
		BodyRequired:    op.BodyRequired,
		InputSchema:     slices.Clone(op.InputSchema),
		ResponseHeaders: maps.Clone(op.ResponseHeaders),
	}
}

func (r *operationRegistry) load() parsedRegistry {
	r.once.Do(func() {
		r.parsed = r.parse()
	})
	return r.parsed
}

func (r *operationRegistry) operations() []Operation {
	cached := r.load().operations
	cloned := make([]Operation, len(cached))
	for i, op := range cached {
		cloned[i] = cloneOperation(op)
	}
	return cloned
}

func (r *operationRegistry) lookup(name string) (Operation, bool) {
	op, ok := r.load().byName[name]
	if !ok {
		return Operation{}, false
	}
	return cloneOperation(op), true
}

// Operations returns an independent registry so callers cannot change other
// clients' contract metadata.
func Operations() []Operation {
	return cachedRegistry.operations()
}

// Lookup finds a management-token operation by its contract operationId.
func Lookup(name string) (Operation, bool) {
	return cachedRegistry.lookup(name)
}

// ResponseMetadata returns only the safe response facts declared by this
// operation's contract. Parent ETags describe the committed atomic transition,
// including replay, rather than a later read of mutable parent state.
func (operation Operation) ResponseMetadata(header http.Header) map[string]string {
	metadata := map[string]string{}
	for name, field := range operation.ResponseHeaders {
		if value := header.Get(name); value != "" {
			metadata[field] = value
		}
	}
	return metadata
}
