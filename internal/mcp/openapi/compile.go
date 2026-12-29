package openapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"go.yaml.in/yaml/v3"

	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	MaxSpecBytes        = 4 << 20 // 4 MiB
	MaxTools            = 128
	MaxDescriptionBytes = 4096
	MaxSchemaBytes      = 64 << 10 // 64 KiB
	MaxCatalogBytes     = 1 << 20  // 1 MiB
	defaultFetchTimeout = 10 * time.Second
)

var (
	validToolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	nonToolChars  = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)
	methodOrder   = []string{
		http.MethodGet,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodHead,
		http.MethodOptions,
	}
)

// CompileError reports an actionable OpenAPI specification compilation or validation error.
type CompileError struct {
	Field   string
	Message string
}

func (e *CompileError) Error() string {
	return e.Message
}

func fail(field, message string) error {
	return &CompileError{Field: field, Message: message}
}

// Options configures OpenAPI specification loading and compilation.
type Options struct {
	Spec            string
	SpecURL         string
	BaseURL         string
	AllowOperations []string
	BlockOperations []string
	ToolOverrides   map[string]routing.MCPOpenAPIOverride
	Credential      []byte
	Timeout         time.Duration
}

// Compiled holds the compiled OpenAPI binding and resolved egress-validated base URL.
type Compiled struct {
	BaseURL string
	Binding *routing.MCPOpenAPIBinding
}

// LoadAndCompile loads an OpenAPI 3.0, OpenAPI 3.1, or Swagger 2.0 specification from
// either inline Spec content or an egress-validated SpecURL and compiles it into MCP tool bindings.
func LoadAndCompile(ctx context.Context, policy *egress.Policy, opts Options) (*Compiled, error) {
	if policy == nil {
		return nil, fail("openapi", "OpenAPI compilation requires provider egress policy.")
	}
	rawSpec := strings.TrimSpace(opts.Spec)
	specURL := strings.TrimSpace(opts.SpecURL)
	if rawSpec == "" && specURL == "" {
		return nil, fail("openapi", "Provide either an inline OpenAPI spec or a spec_url.")
	}
	if rawSpec != "" && specURL != "" {
		return nil, fail("openapi", "Provide either an inline OpenAPI spec or a spec_url, not both.")
	}

	var data []byte
	if specURL != "" {
		validatedURL, err := policy.ValidateEndpoint(specURL)
		if err != nil {
			return nil, fail("openapi.spec_url", "The OpenAPI spec URL is not permitted by provider egress policy.")
		}
		specURL = validatedURL.String()
		fetched, err := fetchSpec(ctx, policy, specURL, opts.Credential, opts.Timeout)
		if err != nil {
			return nil, err
		}
		data = fetched
	} else {
		if len(rawSpec) > MaxSpecBytes {
			return nil, fail("openapi.spec", "The OpenAPI specification exceeds the 4 MiB size limit.")
		}
		data = []byte(rawSpec)
	}

	return CompileBytes(data, policy, Options{
		SpecURL:         specURL,
		BaseURL:         opts.BaseURL,
		AllowOperations: opts.AllowOperations,
		BlockOperations: opts.BlockOperations,
		ToolOverrides:   opts.ToolOverrides,
		Credential:      opts.Credential,
	})
}

func fetchSpec(ctx context.Context, policy *egress.Policy, specURL string, credential []byte, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, specURL, nil)
	if err != nil {
		return nil, fail("openapi.spec_url", "The OpenAPI spec URL is invalid.")
	}
	req.Header.Set("Accept", "application/json, application/yaml, text/yaml, */*")
	if len(credential) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(credential))
	}
	client := policy.Client(timeout)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return nil, fail("openapi.spec_url", "Could not fetch the OpenAPI specification from spec_url.")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fail("openapi.spec_url", fmt.Sprintf("Fetching OpenAPI spec returned HTTP %d.", resp.StatusCode))
	}
	reader := &io.LimitedReader{R: resp.Body, N: MaxSpecBytes + 1}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, fail("openapi.spec_url", "Failed to read the OpenAPI specification response body.")
	}
	if len(body) > MaxSpecBytes {
		return nil, fail("openapi.spec_url", "The remote OpenAPI specification exceeds the 4 MiB size limit.")
	}
	return body, nil
}

// CompileBytes parses and compiles raw JSON or YAML OpenAPI/Swagger bytes into MCP tool bindings.
func CompileBytes(data []byte, policy *egress.Policy, opts Options) (*Compiled, error) {
	if policy == nil {
		return nil, fail("openapi", "OpenAPI compilation requires provider egress policy.")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fail("openapi.spec", "The OpenAPI specification is empty.")
	}
	if len(trimmed) > MaxSpecBytes {
		return nil, fail("openapi.spec", "The OpenAPI specification exceeds the 4 MiB size limit.")
	}

	rawDoc, err := parseToMap(trimmed)
	if err != nil {
		return nil, fail("openapi.spec", "The OpenAPI specification must be valid JSON or YAML: "+err.Error())
	}

	if err := rejectExternalRefs(rawDoc); err != nil {
		return nil, fail("openapi.spec", err.Error())
	}

	doc, err := loadOpenAPI3(rawDoc)
	if err != nil {
		return nil, fail("openapi.spec", err.Error())
	}

	baseURL, err := resolveBaseURL(doc, strings.TrimSpace(opts.BaseURL), strings.TrimSpace(opts.SpecURL), policy)
	if err != nil {
		return nil, err
	}

	ops, err := compileOperations(doc, opts)
	if err != nil {
		return nil, err
	}

	binding := &routing.MCPOpenAPIBinding{
		SpecURL:         strings.TrimSpace(opts.SpecURL),
		BaseURL:         strings.TrimSpace(opts.BaseURL),
		AllowOperations: cleanStringSlice(opts.AllowOperations),
		BlockOperations: cleanStringSlice(opts.BlockOperations),
		ToolOverrides:   cleanOverrides(opts.ToolOverrides),
		Operations:      ops,
	}
	return &Compiled{BaseURL: baseURL, Binding: binding}, nil
}

func parseToMap(data []byte) (map[string]any, error) {
	if data[0] == '{' {
		var obj map[string]any
		if err := json.Unmarshal(data, &obj); err != nil {
			return nil, err
		}
		if obj == nil {
			return nil, errors.New("specification root must be a JSON object")
		}
		return obj, nil
	}
	var node any
	if err := yaml.Unmarshal(data, &node); err != nil {
		return nil, err
	}
	normalized, err := normalizeYAML(node)
	if err != nil {
		return nil, err
	}
	obj, ok := normalized.(map[string]any)
	if !ok || obj == nil {
		return nil, errors.New("specification root must be a YAML mapping")
	}
	return obj, nil
}

func normalizeYAML(v any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			nv, err := normalizeYAML(val)
			if err != nil {
				return nil, err
			}
			out[k] = nv
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, ok := k.(string)
			if !ok {
				ks = fmt.Sprint(k)
			}
			nv, err := normalizeYAML(val)
			if err != nil {
				return nil, err
			}
			out[ks] = nv
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			nv, err := normalizeYAML(item)
			if err != nil {
				return nil, err
			}
			out[i] = nv
		}
		return out, nil
	default:
		return v, nil
	}
}

func rejectExternalRefs(v any) error {
	switch x := v.(type) {
	case map[string]any:
		if refVal, ok := x["$ref"]; ok {
			if refStr, ok := refVal.(string); ok {
				if !strings.HasPrefix(refStr, "#/") {
					return fmt.Errorf("external $ref %q is not permitted; only local #/ references are allowed", refStr)
				}
			}
		}
		for _, val := range x {
			if err := rejectExternalRefs(val); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := rejectExternalRefs(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadOpenAPI3(raw map[string]any) (*openapi3.T, error) {
	if swaggerVer, ok := raw["swagger"].(string); ok {
		if !strings.HasPrefix(swaggerVer, "2.0") {
			return nil, fmt.Errorf("unsupported Swagger version %q; use Swagger 2.0, OpenAPI 3.0.x, or OpenAPI 3.1.x", swaggerVer)
		}
		jsonBytes, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("failed to encode Swagger 2.0 document: %w", err)
		}
		var doc2 openapi2.T
		if err := json.Unmarshal(jsonBytes, &doc2); err != nil {
			return nil, fmt.Errorf("invalid Swagger 2.0 specification: %w", err)
		}
		doc3, err := openapi2conv.ToV3(&doc2)
		if err != nil {
			return nil, fmt.Errorf("failed to convert Swagger 2.0 specification to OpenAPI 3: %w", err)
		}
		loader := openapi3.NewLoader()
		loader.IsExternalRefsAllowed = false
		if err := loader.ResolveRefsIn(doc3, nil); err != nil {
			return nil, fmt.Errorf("failed to resolve references in Swagger 2.0 specification: %w", err)
		}
		return doc3, nil
	}

	openapiVer, ok := raw["openapi"].(string)
	if !ok || openapiVer == "" {
		return nil, errors.New("missing \"openapi\" or \"swagger\" version field")
	}
	switch {
	case strings.HasPrefix(openapiVer, "3.0."):
		// Native OpenAPI 3.0.x
	case strings.HasPrefix(openapiVer, "3.1."):
		// Normalize OpenAPI 3.1.x JSON Schema idioms for kin-openapi loading.
		normalizeOpenAPI31(raw)
		raw["openapi"] = "3.0.3"
	default:
		return nil, fmt.Errorf("unsupported OpenAPI version %q; use Swagger 2.0, OpenAPI 3.0.x, or OpenAPI 3.1.x", openapiVer)
	}

	jsonBytes, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to encode OpenAPI document: %w", err)
	}
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = false
	doc, err := loader.LoadFromData(jsonBytes)
	if err != nil {
		return nil, fmt.Errorf("invalid OpenAPI specification: %w", err)
	}
	if doc.Paths == nil || doc.Paths.Len() == 0 {
		return nil, errors.New("OpenAPI specification contains no paths")
	}
	return doc, nil
}

func normalizeOpenAPI31(v any) {
	switch x := v.(type) {
	case map[string]any:
		delete(x, "jsonSchemaDialect")
		if rawType, ok := x["type"].([]any); ok {
			var nonNull []string
			hasNull := false
			for _, item := range rawType {
				if s, ok := item.(string); ok {
					if s == "null" {
						hasNull = true
					} else {
						nonNull = append(nonNull, s)
					}
				}
			}
			if len(nonNull) == 1 {
				x["type"] = nonNull[0]
				if hasNull {
					x["nullable"] = true
				}
			} else if len(nonNull) > 1 {
				delete(x, "type")
				anyOf := make([]any, 0, len(nonNull))
				for _, t := range nonNull {
					anyOf = append(anyOf, map[string]any{"type": t})
				}
				x["anyOf"] = anyOf
				if hasNull {
					x["nullable"] = true
				}
			}
		}
		if exMin, ok := x["exclusiveMinimum"]; ok {
			if _, isBool := exMin.(bool); !isBool {
				x["minimum"] = exMin
				x["exclusiveMinimum"] = true
			}
		}
		if exMax, ok := x["exclusiveMaximum"]; ok {
			if _, isBool := exMax.(bool); !isBool {
				x["maximum"] = exMax
				x["exclusiveMaximum"] = true
			}
		}
		if cVal, ok := x["const"]; ok {
			if _, hasEnum := x["enum"]; !hasEnum {
				x["enum"] = []any{cVal}
			}
			delete(x, "const")
		}
		if examples, ok := x["examples"].([]any); ok && len(examples) > 0 {
			if _, hasExample := x["example"]; !hasExample {
				x["example"] = examples[0]
			}
			delete(x, "examples")
		}
		for _, val := range x {
			normalizeOpenAPI31(val)
		}
	case []any:
		for _, item := range x {
			normalizeOpenAPI31(item)
		}
	}
}

func resolveBaseURL(doc *openapi3.T, override, specURL string, policy *egress.Policy) (string, error) {
	candidate := override
	field := "openapi.base_url"
	if candidate == "" {
		field = "openapi.spec"
		if len(doc.Servers) > 0 && doc.Servers[0] != nil {
			candidate = expandServerURL(doc.Servers[0])
		}
	}
	if candidate == "" {
		return "", fail("openapi.base_url", "OpenAPI specification has no server URL; supply base_url.")
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return "", fail(field, "The resolved OpenAPI base URL is invalid.")
	}
	if !parsed.IsAbs() {
		if specURL == "" {
			return "", fail("openapi.base_url", "The OpenAPI server URL is relative; supply an absolute base_url override.")
		}
		base, err := url.Parse(specURL)
		if err != nil {
			return "", fail("openapi.spec_url", "The OpenAPI spec URL is invalid.")
		}
		parsed = base.ResolveReference(parsed)
	}
	validated, err := policy.ValidateEndpoint(parsed.String())
	if err != nil {
		return "", fail(field, "The resolved OpenAPI base URL is not permitted by provider egress policy.")
	}
	return strings.TrimRight(validated.String(), "/"), nil
}

func expandServerURL(s *openapi3.Server) string {
	result := strings.TrimSpace(s.URL)
	for name, variable := range s.Variables {
		if variable != nil {
			result = strings.ReplaceAll(result, "{"+name+"}", variable.Default)
		}
	}
	return result
}

func compileOperations(doc *openapi3.T, opts Options) ([]routing.MCPOpenAPIOperation, error) {
	if doc.Paths == nil {
		return nil, fail("openapi.spec", "OpenAPI specification contains no paths.")
	}
	paths := doc.Paths.InMatchingOrder()
	slices.Sort(paths)

	allowSet := makeFilterSet(opts.AllowOperations)
	blockSet := makeFilterSet(opts.BlockOperations)
	overrideMap := makeOverrideMap(opts.ToolOverrides)

	token := string(opts.Credential)
	usedNames := map[string]bool{}
	ops := make([]routing.MCPOpenAPIOperation, 0)

	for _, path := range paths {
		pathItem := doc.Paths.Value(path)
		if pathItem == nil {
			continue
		}
		for _, method := range methodOrder {
			op := pathItem.GetOperation(method)
			if op == nil {
				continue
			}
			methodPath := method + " " + path
			defaultName := deriveToolName(op.OperationID, method, path)

			if len(allowSet) > 0 && !matchesFilter(allowSet, op.OperationID, methodPath, defaultName) {
				continue
			}
			if len(blockSet) > 0 && matchesFilter(blockSet, op.OperationID, methodPath, defaultName) {
				continue
			}

			toolName := defaultName
			description := strings.TrimSpace(op.Summary)
			if desc := strings.TrimSpace(op.Description); desc != "" {
				if description == "" {
					description = desc
				} else if !strings.Contains(desc, description) {
					description = description + "\n\n" + desc
				}
			}

			override, hasOverride := lookupOverride(overrideMap, op.OperationID, methodPath, defaultName)
			if hasOverride {
				if strings.TrimSpace(override.Name) != "" {
					toolName = strings.TrimSpace(override.Name)
				}
				if override.Description != "" {
					description = strings.TrimSpace(override.Description)
				}
			}

			if !validToolName.MatchString(toolName) {
				return nil, fail("openapi.tool_overrides", fmt.Sprintf("Tool name %q must match ^[A-Za-z0-9_.-]{1,128}$.", toolName))
			}
			if usedNames[toolName] {
				if hasOverride && strings.TrimSpace(override.Name) != "" {
					return nil, fail("openapi.tool_overrides", fmt.Sprintf("Duplicate tool name %q.", toolName))
				}
				toolName = disambiguateToolName(toolName, usedNames)
			}
			if len(description) > MaxDescriptionBytes {
				return nil, fail("openapi.spec", fmt.Sprintf("Tool %q description exceeds the %d-byte limit.", toolName, MaxDescriptionBytes))
			}

			compiledOp, err := compileSingleOperation(toolName, op.OperationID, method, path, description, pathItem.Parameters, op)
			if err != nil {
				return nil, err
			}

			if token != "" {
				if strings.Contains(compiledOp.ToolName, token) || strings.Contains(compiledOp.Description, token) || bytes.Contains(compiledOp.InputSchema, opts.Credential) {
					return nil, fail("openapi.spec", fmt.Sprintf("Tool %q reflects the stored credential and was rejected.", compiledOp.ToolName))
				}
			}

			usedNames[compiledOp.ToolName] = true
			ops = append(ops, compiledOp)
			if len(ops) > MaxTools {
				return nil, fail("openapi.spec", fmt.Sprintf("OpenAPI specification exposes more than %d tools; use allow_operations or block_operations to narrow the selection.", MaxTools))
			}
		}
	}

	if len(ops) == 0 {
		return nil, fail("openapi.spec", "The OpenAPI specification does not expose any selectable HTTP operations.")
	}

	slices.SortFunc(ops, func(a, b routing.MCPOpenAPIOperation) int {
		return cmp.Compare(a.ToolName, b.ToolName)
	})

	// Check total catalog size bound (matching CertifyCatalog).
	tools := make([]routing.MCPTool, len(ops))
	for i, op := range ops {
		tools[i] = routing.MCPTool{Name: op.ToolName, Description: op.Description, InputSchema: op.InputSchema}
	}
	encoded, err := json.Marshal(tools)
	if err != nil || len(encoded) > MaxCatalogBytes {
		return nil, fail("openapi.spec", "Compiled OpenAPI tool catalog exceeds the 1 MiB limit; reduce selected operations.")
	}

	return ops, nil
}

func compileSingleOperation(toolName, operationID, method, path, description string, pathParams openapi3.Parameters, op *openapi3.Operation) (routing.MCPOpenAPIOperation, error) {
	mergedParams := mergeParameters(pathParams, op.Parameters)

	properties := map[string]any{}
	required := []string{}
	params := make([]routing.MCPOpenAPIParameter, 0, len(mergedParams))
	usedPropNames := map[string]bool{}

	for _, p := range mergedParams {
		if p == nil || (p.In != "path" && p.In != "query" && p.In != "header") {
			continue
		}
		propName := p.Name
		if usedPropNames[propName] {
			propName = p.In + "_" + p.Name
		}
		usedPropNames[propName] = true

		propSchema := map[string]any{"type": "string"}
		if p.Schema != nil && p.Schema.Value != nil {
			propSchema = schemaToJSON(p.Schema.Value, map[*openapi3.Schema]bool{})
		}
		if desc := strings.TrimSpace(p.Description); desc != "" {
			if _, exists := propSchema["description"]; !exists {
				propSchema["description"] = desc
			}
		}
		properties[propName] = propSchema
		isRequired := p.Required || p.In == "path"
		if isRequired {
			required = append(required, propName)
		}
		params = append(params, routing.MCPOpenAPIParameter{
			PropertyName: propName,
			Name:         p.Name,
			In:           p.In,
			Required:     isRequired,
		})
	}

	var bodyMediaType, bodyProperty string
	var bodyIsRoot bool

	if op.RequestBody != nil && op.RequestBody.Value != nil {
		rb := op.RequestBody.Value
		mediaType, media := selectRequestMedia(rb.Content)
		if media != nil {
			bodyMediaType = mediaType
			var bodySchema map[string]any
			if media.Schema != nil && media.Schema.Value != nil {
				bodySchema = schemaToJSON(media.Schema.Value, map[*openapi3.Schema]bool{})
			} else {
				bodySchema = map[string]any{"type": "object"}
			}
			if canFlattenBody(bodySchema, usedPropNames) {
				bodyIsRoot = true
				bodyProps, _ := bodySchema["properties"].(map[string]any)
				for k, v := range bodyProps {
					properties[k] = v
					usedPropNames[k] = true
				}
				if bodyReq, ok := bodySchema["required"].([]string); ok {
					for _, r := range bodyReq {
						if !slices.Contains(required, r) {
							required = append(required, r)
						}
					}
				}
			} else {
				bodyProperty = "body"
				if usedPropNames[bodyProperty] {
					bodyProperty = "request_body"
				}
				usedPropNames[bodyProperty] = true
				if desc := strings.TrimSpace(rb.Description); desc != "" {
					if _, exists := bodySchema["description"]; !exists {
						bodySchema["description"] = desc
					}
				}
				properties[bodyProperty] = bodySchema
				if rb.Required {
					required = append(required, bodyProperty)
				}
			}
		}
	}

	slices.Sort(required)
	schemaObj := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schemaObj["required"] = required
	}

	rawSchema, err := json.Marshal(schemaObj)
	if err != nil {
		return routing.MCPOpenAPIOperation{}, fail("openapi.spec", fmt.Sprintf("Failed to serialize JSON Schema for tool %q.", toolName))
	}
	if len(rawSchema) > MaxSchemaBytes {
		return routing.MCPOpenAPIOperation{}, fail("openapi.spec", fmt.Sprintf("Tool %q input schema exceeds the 64 KiB limit.", toolName))
	}
	if err := routing.ValidateToolSchema(rawSchema); err != nil {
		return routing.MCPOpenAPIOperation{}, fail("openapi.spec", fmt.Sprintf("Tool %q produced an invalid JSON Schema: %v", toolName, err))
	}

	return routing.MCPOpenAPIOperation{
		ToolName:      toolName,
		OperationID:   operationID,
		Method:        method,
		Path:          path,
		Description:   description,
		InputSchema:   rawSchema,
		Parameters:    params,
		BodyMediaType: bodyMediaType,
		BodyProperty:  bodyProperty,
		BodyIsRoot:    bodyIsRoot,
	}, nil
}

func mergeParameters(pathParams, opParams openapi3.Parameters) []*openapi3.Parameter {
	byKey := map[string]*openapi3.Parameter{}
	order := []string{}
	add := func(list openapi3.Parameters) {
		for _, ref := range list {
			if ref == nil || ref.Value == nil {
				continue
			}
			p := ref.Value
			key := p.In + "\x00" + p.Name
			if _, exists := byKey[key]; !exists {
				order = append(order, key)
			}
			byKey[key] = p
		}
	}
	add(pathParams)
	add(opParams)
	out := make([]*openapi3.Parameter, 0, len(order))
	for _, key := range order {
		out = append(out, byKey[key])
	}
	return out
}

func selectRequestMedia(content openapi3.Content) (string, *openapi3.MediaType) {
	if len(content) == 0 {
		return "", nil
	}
	if m, ok := content["application/json"]; ok && m != nil {
		return "application/json", m
	}
	keys := make([]string, 0, len(content))
	for k := range content {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.HasSuffix(strings.ToLower(k), "+json") && content[k] != nil {
			return k, content[k]
		}
	}
	if m, ok := content["application/x-www-form-urlencoded"]; ok && m != nil {
		return "application/x-www-form-urlencoded", m
	}
	if m, ok := content["text/plain"]; ok && m != nil {
		return "text/plain", m
	}
	return "", nil
}

func canFlattenBody(bodySchema map[string]any, usedPropNames map[string]bool) bool {
	if bodySchema["type"] != "object" {
		return false
	}
	props, ok := bodySchema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return false
	}
	for k := range props {
		if usedPropNames[k] {
			return false
		}
	}
	return true
}

func schemaToJSON(s *openapi3.Schema, visiting map[*openapi3.Schema]bool) map[string]any {
	if s == nil || visiting[s] {
		return map[string]any{}
	}
	visiting[s] = true
	defer delete(visiting, s)

	out := map[string]any{}
	if s.Type != nil && len(*s.Type) > 0 {
		types := *s.Type
		if len(types) == 1 {
			if s.Nullable && types[0] != "null" {
				out["type"] = []string{types[0], "null"}
			} else {
				out["type"] = types[0]
			}
		} else {
			out["type"] = []string(types)
		}
	}
	if s.Description != "" {
		out["description"] = s.Description
	}
	if s.Format != "" {
		out["format"] = s.Format
	}
	if len(s.Enum) > 0 {
		out["enum"] = s.Enum
	}
	if s.Default != nil {
		out["default"] = s.Default
	}
	if s.ExclusiveMin.Value != nil {
		out["exclusiveMinimum"] = *s.ExclusiveMin.Value
	} else if s.Min != nil {
		if s.ExclusiveMin.IsTrue() {
			out["exclusiveMinimum"] = *s.Min
		} else {
			out["minimum"] = *s.Min
		}
	}
	if s.ExclusiveMax.Value != nil {
		out["exclusiveMaximum"] = *s.ExclusiveMax.Value
	} else if s.Max != nil {
		if s.ExclusiveMax.IsTrue() {
			out["exclusiveMaximum"] = *s.Max
		} else {
			out["maximum"] = *s.Max
		}
	}
	if s.MinLength > 0 {
		out["minLength"] = s.MinLength
	}
	if s.MaxLength != nil {
		out["maxLength"] = *s.MaxLength
	}
	if s.Pattern != "" {
		out["pattern"] = s.Pattern
	}
	if s.MinItems > 0 {
		out["minItems"] = s.MinItems
	}
	if s.MaxItems != nil {
		out["maxItems"] = *s.MaxItems
	}
	if s.UniqueItems {
		out["uniqueItems"] = true
	}
	if s.Items != nil && s.Items.Value != nil {
		out["items"] = schemaToJSON(s.Items.Value, visiting)
	}
	if len(s.Properties) > 0 {
		props := make(map[string]any, len(s.Properties))
		for name, propRef := range s.Properties {
			if propRef != nil && propRef.Value != nil {
				props[name] = schemaToJSON(propRef.Value, visiting)
			} else {
				props[name] = map[string]any{}
			}
		}
		out["properties"] = props
		if _, hasType := out["type"]; !hasType {
			out["type"] = "object"
		}
	}
	if len(s.Required) > 0 {
		req := slices.Clone(s.Required)
		slices.Sort(req)
		out["required"] = req
	}
	if s.AdditionalProperties.Has != nil {
		out["additionalProperties"] = *s.AdditionalProperties.Has
	} else if s.AdditionalProperties.Schema != nil && s.AdditionalProperties.Schema.Value != nil {
		out["additionalProperties"] = schemaToJSON(s.AdditionalProperties.Schema.Value, visiting)
	}
	if len(s.AnyOf) > 0 {
		items := make([]any, 0, len(s.AnyOf))
		for _, ref := range s.AnyOf {
			if ref != nil && ref.Value != nil {
				items = append(items, schemaToJSON(ref.Value, visiting))
			}
		}
		if len(items) > 0 {
			out["anyOf"] = items
		}
	}
	if len(s.OneOf) > 0 {
		items := make([]any, 0, len(s.OneOf))
		for _, ref := range s.OneOf {
			if ref != nil && ref.Value != nil {
				items = append(items, schemaToJSON(ref.Value, visiting))
			}
		}
		if len(items) > 0 {
			out["oneOf"] = items
		}
	}
	if len(s.AllOf) > 0 {
		items := make([]any, 0, len(s.AllOf))
		for _, ref := range s.AllOf {
			if ref != nil && ref.Value != nil {
				items = append(items, schemaToJSON(ref.Value, visiting))
			}
		}
		if len(items) > 0 {
			out["allOf"] = items
		}
	}
	return out
}

func deriveToolName(operationID, method, path string) string {
	raw := strings.TrimSpace(operationID)
	if raw == "" {
		cleanedPath := strings.NewReplacer("{", "", "}", "").Replace(path)
		raw = strings.ToLower(method) + "_" + cleanedPath
	}
	sanitized := nonToolChars.ReplaceAllString(raw, "_")
	sanitized = strings.Trim(sanitized, "_")
	if sanitized == "" {
		sanitized = strings.ToLower(method) + "_operation"
	}
	if len(sanitized) > 128 {
		sanitized = sanitized[:128]
	}
	return sanitized
}

func disambiguateToolName(base string, used map[string]bool) string {
	for i := 2; i < 1000; i++ {
		suffix := fmt.Sprintf("_%d", i)
		candidate := base
		if len(candidate)+len(suffix) > 128 {
			candidate = candidate[:128-len(suffix)]
		}
		candidate += suffix
		if !used[candidate] {
			return candidate
		}
	}
	return base
}

func makeFilterSet(entries []string) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed != "" {
			out[strings.ToLower(trimmed)] = true
		}
	}
	return out
}

func matchesFilter(set map[string]bool, operationID, methodPath, toolName string) bool {
	if operationID != "" && set[strings.ToLower(operationID)] {
		return true
	}
	if set[strings.ToLower(methodPath)] {
		return true
	}
	return set[strings.ToLower(toolName)]
}

func makeOverrideMap(overrides map[string]routing.MCPOpenAPIOverride) map[string]routing.MCPOpenAPIOverride {
	out := make(map[string]routing.MCPOpenAPIOverride, len(overrides))
	for k, v := range overrides {
		trimmed := strings.TrimSpace(k)
		if trimmed != "" {
			out[strings.ToLower(trimmed)] = v
		}
	}
	return out
}

func lookupOverride(overrides map[string]routing.MCPOpenAPIOverride, operationID, methodPath, toolName string) (routing.MCPOpenAPIOverride, bool) {
	if operationID != "" {
		if v, ok := overrides[strings.ToLower(operationID)]; ok {
			return v, true
		}
	}
	if v, ok := overrides[strings.ToLower(methodPath)]; ok {
		return v, true
	}
	v, ok := overrides[strings.ToLower(toolName)]
	return v, ok
}

func cleanStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cleanOverrides(in map[string]routing.MCPOpenAPIOverride) map[string]routing.MCPOpenAPIOverride {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]routing.MCPOpenAPIOverride, len(in))
	for k, v := range in {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			out[trimmed] = routing.MCPOpenAPIOverride{
				Name:        strings.TrimSpace(v.Name),
				Description: strings.TrimSpace(v.Description),
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
