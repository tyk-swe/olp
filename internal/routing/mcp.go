package routing

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/pricing"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"golang.org/x/net/http/httpguts"
)

type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type MCPTransport string

const (
	MCPStreamableHTTP MCPTransport = "streamable_http"
	MCPStdio          MCPTransport = "stdio"
	MCPOpenAPI        MCPTransport = "openapi"
)

func (t MCPTransport) Valid() bool {
	return t == MCPStreamableHTTP || t == MCPStdio || t == MCPOpenAPI
}

func (t MCPTransport) OrDefault() MCPTransport {
	if t == "" {
		return MCPStreamableHTTP
	}
	return t
}

const (
	MaxMCPServers             = 1024
	DefaultToolCallsPerMinute = int64(60)
	DefaultToolMaxConcurrency = int64(8)
	MaxToolCallsPerMinute     = int64(60000)
	MaxToolConcurrency        = int64(1024)
)

type MCPOAuth = agent.OAuth

type MCPDelegation struct {
	Issuer   string `json:"issuer"`
	Audience string `json:"audience"`
}

func (d *MCPDelegation) Clone() *MCPDelegation {
	if d == nil {
		return nil
	}
	return &MCPDelegation{Issuer: d.Issuer, Audience: d.Audience}
}

func (d *MCPDelegation) Valid() bool {
	if d == nil {
		return true
	}
	parsed, err := url.Parse(d.Issuer)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == "" && parsed.RawQuery == "" && len(d.Issuer) <= 2048 && len(d.Audience) > 0 && len(d.Audience) <= 2048 && !strings.ContainsAny(d.Audience, "\r\n\x00")
}

type MCPStdioBinding struct {
	Executable string `json:"executable"`
	Digest     string `json:"digest"`
}

func (b *MCPStdioBinding) Clone() *MCPStdioBinding {
	if b == nil {
		return nil
	}
	copied := *b
	return &copied
}
func (b *MCPStdioBinding) Valid() bool {
	return b != nil && ids.ValidExecutable(b.Executable) && ids.ValidExecutableDigest(b.Digest)
}

type MCPOpenAPIOverride struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type MCPOpenAPIParameter struct {
	PropertyName string `json:"property_name"`
	Name         string `json:"name"`
	In           string `json:"in"`
	Required     bool   `json:"required,omitempty"`
	Style        string `json:"style,omitempty"`
	Explode      *bool  `json:"explode,omitempty"`
}

func DefaultOpenAPIParameterStyle(in string) string {
	switch in {
	case "path", "header":
		return "simple"
	case "query":
		return "form"
	default:
		return ""
	}
}

func DefaultOpenAPIParameterExplode(style string) bool {
	return style == "form" || style == "deepObject"
}

func EffectiveOpenAPIParameterStyle(in, style string, explode *bool) (string, bool) {
	if style == "" {
		style = DefaultOpenAPIParameterStyle(in)
	}
	if explode != nil {
		return style, *explode
	}
	return style, DefaultOpenAPIParameterExplode(style)
}

func ValidOpenAPIParameterStyle(in, style string, explode *bool) bool {
	effectiveStyle, effectiveExplode := EffectiveOpenAPIParameterStyle(in, style, explode)
	switch in {
	case "path":
		return effectiveStyle == "simple" || effectiveStyle == "label" || effectiveStyle == "matrix"
	case "header":
		return effectiveStyle == "simple"
	case "query":
		switch effectiveStyle {
		case "form", "spaceDelimited", "pipeDelimited":
			return true
		case "deepObject":
			return effectiveExplode
		default:
			return false
		}
	default:
		return false
	}
}

func CloneOpenAPIParameters(params []MCPOpenAPIParameter) []MCPOpenAPIParameter {
	if params == nil {
		return nil
	}
	copied := make([]MCPOpenAPIParameter, len(params))
	for i, param := range params {
		param.Explode = ptr.Clone(param.Explode)
		copied[i] = param
	}
	return copied
}

type MCPOpenAPIOperation struct {
	ToolName      string                `json:"tool_name"`
	OperationID   string                `json:"operation_id,omitempty"`
	Method        string                `json:"method"`
	Path          string                `json:"path"`
	Description   string                `json:"description,omitempty"`
	InputSchema   json.RawMessage       `json:"input_schema"`
	Parameters    []MCPOpenAPIParameter `json:"parameters,omitempty"`
	BodyMediaType string                `json:"body_media_type,omitempty"`
	BodyProperty  string                `json:"body_property,omitempty"`
	BodyIsRoot    bool                  `json:"body_is_root,omitempty"`
}

type MCPOpenAPIBinding struct {
	SpecURL         string                        `json:"spec_url,omitempty"`
	BaseURL         string                        `json:"base_url,omitempty"`
	AllowOperations []string                      `json:"allow_operations,omitempty"`
	BlockOperations []string                      `json:"block_operations,omitempty"`
	ToolOverrides   map[string]MCPOpenAPIOverride `json:"tool_overrides,omitempty"`
	Operations      []MCPOpenAPIOperation         `json:"operations"`
}

func (b *MCPOpenAPIBinding) Clone() *MCPOpenAPIBinding {
	if b == nil {
		return nil
	}
	copied := &MCPOpenAPIBinding{
		SpecURL:         b.SpecURL,
		BaseURL:         b.BaseURL,
		AllowOperations: slices.Clone(b.AllowOperations),
		BlockOperations: slices.Clone(b.BlockOperations),
	}
	if len(b.ToolOverrides) > 0 {
		copied.ToolOverrides = make(map[string]MCPOpenAPIOverride, len(b.ToolOverrides))
		maps.Copy(copied.ToolOverrides, b.ToolOverrides)
	}
	if b.Operations != nil {
		copied.Operations = make([]MCPOpenAPIOperation, len(b.Operations))
		for i, op := range b.Operations {
			copied.Operations[i] = MCPOpenAPIOperation{
				ToolName:      op.ToolName,
				OperationID:   op.OperationID,
				Method:        op.Method,
				Path:          op.Path,
				Description:   op.Description,
				InputSchema:   slices.Clone(op.InputSchema),
				Parameters:    CloneOpenAPIParameters(op.Parameters),
				BodyMediaType: op.BodyMediaType,
				BodyProperty:  op.BodyProperty,
				BodyIsRoot:    op.BodyIsRoot,
			}
		}
	}
	return copied
}

// ValidOpenAPIHeader keeps argument-controlled headers separate from
// transport framing, credential and proxy routing headers.
func ValidOpenAPIHeader(name string) bool {
	if !httpguts.ValidHeaderFieldName(name) {
		return false
	}
	key := strings.ToLower(name)
	if strings.HasPrefix(key, "x-forwarded-") || strings.HasPrefix(key, "proxy-") {
		return false
	}
	switch key {
	case "host", "authorization", "cookie", "connection", "transfer-encoding", "content-length", "content-type", "content-encoding", "upgrade", "trailer", "te", "forwarded", "x-http-method-override", "x-method-override", "x-original-url", "x-rewrite-url":
		return false
	}
	return true
}

func (b *MCPOpenAPIBinding) Valid() bool {
	if b == nil || len(b.SpecURL) > 2048 || len(b.BaseURL) > 2048 || len(b.Operations) == 0 || len(b.Operations) > 128 {
		return false
	}
	seen := make(map[string]bool, len(b.Operations))
	for _, op := range b.Operations {
		if op.ToolName == "" || len(op.ToolName) > 128 || seen[op.ToolName] || op.Method == "" || op.Path == "" || len(op.Description) > 4096 || len(op.InputSchema) == 0 || len(op.InputSchema) > 64<<10 {
			return false
		}
		switch op.Method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		default:
			return false
		}
		if !strings.HasPrefix(op.Path, "/") || strings.HasPrefix(op.Path, "//") || strings.ContainsAny(op.Path, "?#\\") || strings.Contains(op.Path, "..") {
			return false
		}
		path := op.Path
		for _, param := range op.Parameters {
			if param.In == "header" && !ValidOpenAPIHeader(param.Name) {
				return false
			}
			if param.In == "path" {
				placeholder := "{" + param.Name + "}"
				if !param.Required || !strings.Contains(path, placeholder) {
					return false
				}
				path = strings.ReplaceAll(path, placeholder, "")
			}
			if param.PropertyName == "" || param.Name == "" || (param.In != "path" && param.In != "query" && param.In != "header") {
				return false
			}
			if !ValidOpenAPIParameterStyle(param.In, param.Style, param.Explode) {
				return false
			}
		}
		if strings.ContainsAny(path, "{}") {
			return false
		}
		seen[op.ToolName] = true
	}
	return true
}

// CompiledMCPOpenAPIParameter provides read-only access to a validated OpenAPI
// parameter definition without exposing mutable pointers.
type CompiledMCPOpenAPIParameter struct {
	propertyName string
	name         string
	in           string
	style        string
	required     bool
	explodeSet   bool
	explodeVal   bool
}

func compileOpenAPIParameter(p MCPOpenAPIParameter) CompiledMCPOpenAPIParameter {
	compiled := CompiledMCPOpenAPIParameter{
		propertyName: p.PropertyName,
		name:         p.Name,
		in:           p.In,
		style:        p.Style,
		required:     p.Required,
	}
	if p.Explode != nil {
		compiled.explodeSet = true
		compiled.explodeVal = *p.Explode
	}
	return compiled
}

func (p CompiledMCPOpenAPIParameter) PropertyName() string { return p.propertyName }
func (p CompiledMCPOpenAPIParameter) Name() string         { return p.name }
func (p CompiledMCPOpenAPIParameter) In() string           { return p.in }
func (p CompiledMCPOpenAPIParameter) Required() bool       { return p.required }
func (p CompiledMCPOpenAPIParameter) Style() string        { return p.style }
func (p CompiledMCPOpenAPIParameter) Explode() (bool, bool) {
	return p.explodeVal, p.explodeSet
}
func (p CompiledMCPOpenAPIParameter) EffectiveStyle() (string, bool) {
	style := p.style
	if style == "" {
		style = DefaultOpenAPIParameterStyle(p.in)
	}
	if p.explodeSet {
		return style, p.explodeVal
	}
	return style, DefaultOpenAPIParameterExplode(style)
}

// CompiledMCPOpenAPIOperation provides read-only access to a validated OpenAPI
// operation stored inside a CompiledMCPOpenAPIBinding.
type CompiledMCPOpenAPIOperation struct {
	op *MCPOpenAPIOperation
}

func (o CompiledMCPOpenAPIOperation) ToolName() string {
	if o.op == nil {
		return ""
	}
	return o.op.ToolName
}

func (o CompiledMCPOpenAPIOperation) OperationID() string {
	if o.op == nil {
		return ""
	}
	return o.op.OperationID
}

func (o CompiledMCPOpenAPIOperation) Method() string {
	if o.op == nil {
		return ""
	}
	return o.op.Method
}

func (o CompiledMCPOpenAPIOperation) Path() string {
	if o.op == nil {
		return ""
	}
	return o.op.Path
}

func (o CompiledMCPOpenAPIOperation) Description() string {
	if o.op == nil {
		return ""
	}
	return o.op.Description
}

// InputSchemaContains reports whether the raw input schema contains b.
func (o CompiledMCPOpenAPIOperation) InputSchemaContains(b []byte) bool {
	return o.op != nil && bytes.Contains(o.op.InputSchema, b)
}

// InputSchema returns a defensive copy of the operation's input JSON schema.
func (o CompiledMCPOpenAPIOperation) InputSchema() json.RawMessage {
	if o.op == nil {
		return nil
	}
	return slices.Clone(o.op.InputSchema)
}

func (o CompiledMCPOpenAPIOperation) BodyMediaType() string {
	if o.op == nil {
		return ""
	}
	return o.op.BodyMediaType
}

func (o CompiledMCPOpenAPIOperation) BodyProperty() string {
	if o.op == nil {
		return ""
	}
	return o.op.BodyProperty
}

func (o CompiledMCPOpenAPIOperation) BodyIsRoot() bool {
	if o.op == nil {
		return false
	}
	return o.op.BodyIsRoot
}

func (o CompiledMCPOpenAPIOperation) ParameterCount() int {
	if o.op == nil {
		return 0
	}
	return len(o.op.Parameters)
}

// Parameters returns a defensive deep copy of the operation's parameters.
func (o CompiledMCPOpenAPIOperation) Parameters() []MCPOpenAPIParameter {
	if o.op == nil {
		return nil
	}
	return CloneOpenAPIParameters(o.op.Parameters)
}

// ParametersSeq iterates over the operation's parameters in read-only form
// without allocating or exposing mutable pointers.
func (o CompiledMCPOpenAPIOperation) ParametersSeq() iter.Seq[CompiledMCPOpenAPIParameter] {
	return func(yield func(CompiledMCPOpenAPIParameter) bool) {
		if o.op == nil {
			return
		}
		for _, param := range o.op.Parameters {
			if !yield(compileOpenAPIParameter(param)) {
				return
			}
		}
	}
}

// MappingOperation returns a defensive copy of the operation metadata with
// InputSchema omitted for catalog digest calculation.
func (o CompiledMCPOpenAPIOperation) MappingOperation() MCPOpenAPIOperation {
	if o.op == nil {
		return MCPOpenAPIOperation{}
	}
	return MCPOpenAPIOperation{
		ToolName:      o.op.ToolName,
		OperationID:   o.op.OperationID,
		Method:        o.op.Method,
		Path:          o.op.Path,
		Description:   o.op.Description,
		Parameters:    CloneOpenAPIParameters(o.op.Parameters),
		BodyMediaType: o.op.BodyMediaType,
		BodyProperty:  o.op.BodyProperty,
		BodyIsRoot:    o.op.BodyIsRoot,
	}
}

// CompiledMCPOpenAPIBinding is an immutable, opaque, pre-validated and
// pre-indexed handle for an MCPOpenAPIBinding that can be safely shared across
// pinned toolset entries and concurrent tool calls without deep-cloning.
type CompiledMCPOpenAPIBinding struct {
	specURL    string
	baseURL    string
	operations []MCPOpenAPIOperation
	opsByName  map[string]int
	// catalog is precomputed by snapshot compilation and never changes after it.
	catalog *openAPICatalog
}

type openAPICatalog struct {
	endpoint string
	digest   string
	docs     []oif.Document
}

// CatalogDigest returns the catalog digest of the binding served at the
// normalized endpoint, with each operation's parsed input schema in declaration
// order. Handles from a compiled snapshot answer from the precomputed catalog.
func (b *CompiledMCPOpenAPIBinding) CatalogDigest(endpoint string) (string, []oif.Document, error) {
	catalog := b.catalog
	if catalog == nil || catalog.endpoint != endpoint {
		var err error
		if catalog, err = b.compileCatalog(endpoint); err != nil {
			return "", nil, err
		}
	}
	return catalog.digest, catalog.docs, nil
}

// Compile validates and compiles an MCPOpenAPIBinding into an immutable,
// pre-indexed read-only handle.
func (b *MCPOpenAPIBinding) Compile() (*CompiledMCPOpenAPIBinding, error) {
	if !b.Valid() {
		return nil, errors.New("invalid openapi binding")
	}
	return compileMCPOpenAPIBinding(b), nil
}

func compileMCPOpenAPIBinding(b *MCPOpenAPIBinding) *CompiledMCPOpenAPIBinding {
	if b == nil {
		return nil
	}
	ops := make([]MCPOpenAPIOperation, len(b.Operations))
	opsByName := make(map[string]int, len(b.Operations))
	for i, op := range b.Operations {
		ops[i] = MCPOpenAPIOperation{
			ToolName:      op.ToolName,
			OperationID:   op.OperationID,
			Method:        op.Method,
			Path:          op.Path,
			Description:   op.Description,
			InputSchema:   slices.Clone(op.InputSchema),
			Parameters:    CloneOpenAPIParameters(op.Parameters),
			BodyMediaType: op.BodyMediaType,
			BodyProperty:  op.BodyProperty,
			BodyIsRoot:    op.BodyIsRoot,
		}
		opsByName[op.ToolName] = i
	}
	return &CompiledMCPOpenAPIBinding{
		specURL:    b.SpecURL,
		baseURL:    b.BaseURL,
		operations: ops,
		opsByName:  opsByName,
	}
}

func (b *CompiledMCPOpenAPIBinding) SpecURL() string {
	if b == nil {
		return ""
	}
	return b.specURL
}

func (b *CompiledMCPOpenAPIBinding) BaseURL() string {
	if b == nil {
		return ""
	}
	return b.baseURL
}

func (b *CompiledMCPOpenAPIBinding) OperationCount() int {
	if b == nil {
		return 0
	}
	return len(b.operations)
}

// LookupOperation resolves an operation by tool name in O(1) without allocating.
func (b *CompiledMCPOpenAPIBinding) LookupOperation(toolName string) (CompiledMCPOpenAPIOperation, bool) {
	if b == nil {
		return CompiledMCPOpenAPIOperation{}, false
	}
	idx, ok := b.opsByName[toolName]
	if !ok {
		return CompiledMCPOpenAPIOperation{}, false
	}
	return CompiledMCPOpenAPIOperation{op: &b.operations[idx]}, true
}

// Operations iterates over all compiled operations in declaration order.
func (b *CompiledMCPOpenAPIBinding) Operations() iter.Seq[CompiledMCPOpenAPIOperation] {
	return func(yield func(CompiledMCPOpenAPIOperation) bool) {
		if b == nil {
			return
		}
		for i := range b.operations {
			if !yield(CompiledMCPOpenAPIOperation{op: &b.operations[i]}) {
				return
			}
		}
	}
}

type MCPServer struct {
	Delegation           *MCPDelegation     `json:"delegation,omitempty"`
	Stdio                *MCPStdioBinding   `json:"stdio,omitempty"`
	OpenAPI              *MCPOpenAPIBinding `json:"openapi,omitempty"`
	OAuth                *MCPOAuth          `json:"oauth,omitempty"`
	ID                   string             `json:"id"`
	ProjectID            string             `json:"project_id"`
	RevisionID           string             `json:"revision_id"`
	Endpoint             string             `json:"endpoint"`
	Transport            MCPTransport       `json:"transport,omitempty"`
	Protocol             string             `json:"protocol_version"`
	Digest               string             `json:"digest"`
	CredentialID         *string            `json:"credential_id,omitempty"`
	UnitPrice            *string            `json:"unit_price"`
	ToolPrices           map[string]string  `json:"tool_prices,omitempty"`
	CallsPerMinute       int64              `json:"calls_per_minute,omitempty"`
	MaxConcurrency       int64              `json:"max_concurrency,omitempty"`
	PerKeyCallsPerMinute int64              `json:"per_key_calls_per_minute,omitempty"`
	PerKeyMaxConcurrency int64              `json:"per_key_max_concurrency,omitempty"`
	Tools                []MCPTool          `json:"tools"`
}

type MCPToolsetTool struct {
	Classification       string
	Delegation           *MCPDelegation
	Stdio                *MCPStdioBinding
	OpenAPI              *CompiledMCPOpenAPIBinding
	Transport            MCPTransport
	OAuth                *MCPOAuth
	Alias                string
	Name                 string
	Description          string
	InputSchema          json.RawMessage
	ServerID             string
	ServerRevisionID     string
	CatalogDigest        string
	Endpoint             string
	CredentialID         *string
	UnitPrice            *string
	CallsPerMinute       int64
	MaxConcurrency       int64
	PerKeyCallsPerMinute int64
	PerKeyMaxConcurrency int64
	schema               *jsonschema.Schema
}

func ValidToolPrice(value string) bool {
	return pricing.ValidAmount(value)
}

func validToolLimit(value, ceiling int64) bool {
	return value >= 0 && value <= ceiling
}

type ToolLimits struct {
	CallsPerMinute       int64
	MaxConcurrency       int64
	PerKeyCallsPerMinute int64
	PerKeyMaxConcurrency int64
}

func EffectiveToolLimits(callsPerMinute, maxConcurrency, perKeyCallsPerMinute, perKeyMaxConcurrency int64) ToolLimits {
	or := func(value, fallback int64) int64 {
		if value <= 0 {
			return fallback
		}
		return value
	}
	return ToolLimits{
		CallsPerMinute:       or(callsPerMinute, DefaultToolCallsPerMinute),
		MaxConcurrency:       or(maxConcurrency, DefaultToolMaxConcurrency),
		PerKeyCallsPerMinute: or(perKeyCallsPerMinute, DefaultToolCallsPerMinute),
		PerKeyMaxConcurrency: or(perKeyMaxConcurrency, DefaultToolMaxConcurrency),
	}
}

func (l ToolLimits) WithinInstallation() bool {
	return l.CallsPerMinute >= 1 && l.CallsPerMinute <= MaxToolCallsPerMinute &&
		l.PerKeyCallsPerMinute >= 1 && l.PerKeyCallsPerMinute <= MaxToolCallsPerMinute &&
		l.MaxConcurrency >= 1 && l.MaxConcurrency <= MaxToolConcurrency &&
		l.PerKeyMaxConcurrency >= 1 && l.PerKeyMaxConcurrency <= MaxToolConcurrency
}

type MCPDriftedTool struct {
	Alias            string
	Name             string
	ServerID         string
	ServerRevisionID string
	CatalogDigest    string
}

type MCPToolsetResolution struct {
	Tools   []MCPToolsetTool
	Drifted []MCPDriftedTool
	Invalid []MCPDriftedTool
	Missing []MCPDriftedTool
}

type MCPToolsetLookupStatus int

const (
	MCPToolsetLookupNotFound MCPToolsetLookupStatus = iota
	MCPToolsetLookupFound
	MCPToolsetLookupDrifted
	MCPToolsetLookupInvalid
	MCPToolsetLookupMissing
)

type MCPToolsetSummary struct {
	ToolCount    int
	DriftedCount int
	InvalidCount int
	MissingCount int
}

type compiledMCPToolset struct {
	resolution     MCPToolsetResolution
	toolsByAlias   map[string]int
	driftedAliases map[string]struct{}
	invalidAliases map[string]struct{}
	missingAliases map[string]struct{}
}

type mcpNoNetwork struct{}

func (mcpNoNetwork) Load(string) (any, error) {
	return nil, errors.New("schema network loads are refused")
}

var (
	mcpSchemaLimits    = oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 4096}
	mcpArgsLimits      = oif.Limits{MaxBytes: 1 << 20, MaxDepth: 64, MaxNodes: 1 << 16}
	mcpToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	toolSchemaCompiles atomic.Int64
)

// ToolSchemaCompileCount returns the total number of JSON Schema compilations
// performed by compileMCPSchemaDocument. Intended for regression tests.
func ToolSchemaCompileCount() int64 {
	return toolSchemaCompiles.Load()
}

func validateToolSchemaRoot(doc oif.Document) error {
	if !doc.Valid() {
		return errors.New("tool schema must describe an object")
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return errors.New("tool schema must describe an object")
	}
	typeVal, ok := root.Lookup("type")
	if !ok {
		return errors.New("tool schema must describe an object")
	}
	typeStr, ok := typeVal.Chars()
	if !ok || typeStr != "object" {
		return errors.New("tool schema must describe an object")
	}
	return nil
}

// ParseToolSchema parses and validates a tool input schema once against oif.Limits
// and verifies that it describes a JSON object.
func ParseToolSchema(raw json.RawMessage) (oif.Document, error) {
	doc, err := oif.ParseJSON(raw, mcpSchemaLimits)
	if err != nil {
		return oif.Document{}, err
	}
	if err := validateToolSchemaRoot(doc); err != nil {
		return oif.Document{}, err
	}
	return doc, nil
}

// ParseToolSchemaWith parses and validates a tool input schema using a reusable
// oif.Parser. The returned Document is valid only until the next parse call on parser.
func ParseToolSchemaWith(parser *oif.Parser, raw json.RawMessage) (oif.Document, error) {
	doc, err := parser.ParseBytesView(raw, mcpSchemaLimits, false)
	if err != nil {
		return oif.Document{}, err
	}
	if err := validateToolSchemaRoot(doc); err != nil {
		return oif.Document{}, err
	}
	return doc, nil
}

func oifValueToAny(v oif.Value) any {
	switch v.Kind() {
	case oif.Null:
		return nil
	case oif.Boolean:
		return v.Raw() == "true"
	case oif.Number:
		return json.Number(v.Raw())
	case oif.String:
		s, _ := v.Chars()
		return s
	case oif.Array:
		n := v.Len()
		out := make([]any, n)
		for i := range n {
			out[i] = oifValueToAny(v.Elem(i))
		}
		return out
	case oif.Object:
		n := v.Len()
		out := make(map[string]any, n)
		for i := range n {
			m := v.MemberAt(i)
			out[m.Name] = oifValueToAny(m.Value)
		}
		return out
	default:
		return nil
	}
}

func compileMCPSchemaDocument(doc oif.Document) (*jsonschema.Schema, error) {
	if err := validateToolSchemaRoot(doc); err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(mcpNoNetwork{})
	if err := compiler.AddResource("https://olp.invalid/tool-schema", oifValueToAny(doc.Root())); err != nil {
		return nil, err
	}
	toolSchemaCompiles.Add(1)
	return compiler.Compile("https://olp.invalid/tool-schema")
}

func compileMCPSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := ParseToolSchema(raw)
	if err != nil {
		return nil, err
	}
	return compileMCPSchemaDocument(doc)
}

func ValidateToolSchemaDocument(doc oif.Document) error {
	_, err := compileMCPSchemaDocument(doc)
	return err
}

func ValidateToolSchema(raw json.RawMessage) error {
	_, err := compileMCPSchema(raw)
	return err
}

func (b *CompiledMCPOpenAPIBinding) compileCatalog(endpoint string) (*openAPICatalog, error) {
	// Read-only view over the handle's operations; nothing below mutates them.
	binding := &MCPOpenAPIBinding{SpecURL: b.specURL, BaseURL: b.baseURL, Operations: b.operations}
	if !binding.Valid() {
		return nil, errors.New("invalid openapi binding")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || !u.IsAbs() || u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("invalid openapi endpoint")
	}
	normalizedEndpoint := strings.TrimRight(u.String(), "/")
	tools := make([]MCPTool, 0, len(binding.Operations))
	docs := make([]oif.Document, 0, len(binding.Operations))
	seen := make(map[string]bool, len(binding.Operations))
	for _, op := range binding.Operations {
		if !mcpToolNamePattern.MatchString(op.ToolName) || seen[op.ToolName] || len(op.Description) > 4096 || len(op.InputSchema) > 64<<10 || len(tools) >= 128 {
			return nil, errors.New("invalid openapi operation")
		}
		doc, err := ParseToolSchema(op.InputSchema)
		if err != nil {
			return nil, err
		}
		if _, err := compileMCPSchemaDocument(doc); err != nil {
			return nil, err
		}
		input := canonical.Encode(doc.Root())
		seen[op.ToolName] = true
		docs = append(docs, doc)
		tools = append(tools, MCPTool{Name: op.ToolName, Description: op.Description, InputSchema: input})
	}
	slices.SortFunc(tools, func(a, b MCPTool) int { return cmp.Compare(a.Name, b.Name) })
	encoded, err := json.Marshal(tools)
	if err != nil || len(encoded) > 1<<20 {
		return nil, errors.New("openapi catalog exceeds size limit")
	}
	ops := slices.Clone(binding.Operations)
	for i := range ops {
		ops[i].InputSchema = nil
	}
	mapping, err := json.Marshal(ops)
	if err != nil {
		return nil, err
	}
	encoded = append(encoded, '\n')
	encoded = append(encoded, normalizedEndpoint...)
	encoded = append(encoded, '\n')
	encoded = append(encoded, mapping...)
	sum := sha256.Sum256(encoded)
	return &openAPICatalog{endpoint: normalizedEndpoint, digest: hex.EncodeToString(sum[:]), docs: docs}, nil
}

func ValidateToolArguments(schemaRaw, argsRaw json.RawMessage) error {
	schema, err := compileMCPSchema(schemaRaw)
	if err != nil {
		return err
	}
	doc, err := oif.ParseJSON(argsRaw, mcpArgsLimits)
	if err != nil {
		return err
	}
	return schema.Validate(oifValueToAny(doc.Root()))
}

func (t MCPToolsetTool) ValidateArguments(raw json.RawMessage) error {
	if t.schema == nil {
		return errors.New("tool schema is not compiled")
	}
	doc, err := oif.ParseJSON(raw, mcpArgsLimits)
	if err != nil {
		return err
	}
	return t.schema.Validate(oifValueToAny(doc.Root()))
}

func (s *Snapshot) validateMCPServers() error {
	if len(s.MCPServers) > MaxMCPServers {
		return errors.New("too many MCP servers in snapshot")
	}
	seen := map[string]bool{}
	for _, server := range s.MCPServers {
		if !server.Delegation.Valid() || server.Delegation != nil && server.OAuth == nil {
			return fmt.Errorf("MCP delegation requires personal OAuth and valid metadata")
		}
		if server.Transport == MCPStdio && (!server.Stdio.Valid() || server.Endpoint != "" || server.CredentialID != nil || server.OAuth != nil || server.OpenAPI != nil) {
			return errors.New("invalid stdio binding")
		}
		if server.Transport != MCPStdio && server.Stdio != nil {
			return errors.New("stdio binding requires stdio transport")
		}
		if server.Transport == MCPOpenAPI && !server.OpenAPI.Valid() {
			return errors.New("invalid openapi binding")
		}
		if server.Transport != MCPOpenAPI && server.OpenAPI != nil {
			return errors.New("openapi binding requires openapi transport")
		}
		if server.OAuth != nil && !server.OAuth.Valid() {
			return fmt.Errorf("MCP server has invalid OAuth configuration")
		}
		if !validUUID(server.ID) || !validUUID(server.ProjectID) || !validUUID(server.RevisionID) || (server.Transport != MCPStdio && server.Endpoint == "") || len(server.Endpoint) > 2048 || server.Protocol == "" || !ids.ValidToolCatalogDigest(server.Digest) || seen[server.ID] || len(server.Tools) > 128 {
			return fmt.Errorf("MCP server %q is malformed", server.ID)
		}
		if server.CredentialID != nil && !validUUID(*server.CredentialID) {
			return fmt.Errorf("MCP server %q credential reference is malformed", server.ID)
		}
		if server.UnitPrice != nil && !ValidToolPrice(*server.UnitPrice) {
			return fmt.Errorf("MCP server %q unit price is malformed", server.ID)
		}
		if !validToolLimit(server.CallsPerMinute, MaxToolCallsPerMinute) || !validToolLimit(server.PerKeyCallsPerMinute, MaxToolCallsPerMinute) ||
			!validToolLimit(server.MaxConcurrency, MaxToolConcurrency) || !validToolLimit(server.PerKeyMaxConcurrency, MaxToolConcurrency) {
			return fmt.Errorf("MCP server %q tool limits exceed installation limits", server.ID)
		}
		seen[server.ID] = true
		names := map[string]bool{}
		for _, tool := range server.Tools {
			if tool.Name == "" || len(tool.Name) > 128 || len(tool.Description) > 4096 || len(tool.InputSchema) == 0 || len(tool.InputSchema) > 64<<10 || names[tool.Name] {
				return fmt.Errorf("MCP server %q tool is malformed", server.ID)
			}
			names[tool.Name] = true
		}
		if len(server.ToolPrices) > 128 {
			return fmt.Errorf("MCP server %q has too many tool prices", server.ID)
		}
		for name, price := range server.ToolPrices {
			if name == "" || len(name) > 128 || !ValidToolPrice(price) || len(server.Tools) > 0 && !names[name] {
				return fmt.Errorf("MCP server %q tool price is malformed", server.ID)
			}
		}
	}
	return nil
}

func (s *Snapshot) compileMCP() {
	byID := make(map[string]MCPServer, len(s.MCPServers))
	for _, server := range s.MCPServers {
		byID[server.ID] = server
	}
	compiled := map[string]*jsonschema.Schema{}
	compiledOpenAPI := map[string]*CompiledMCPOpenAPIBinding{}
	s.artifacts.mcpTools = map[string]compiledMCPToolset{}
	for _, revision := range s.AgentPublications {
		if revision.Kind != "toolset" || revision.Definition.Toolset == nil {
			continue
		}
		resolution := MCPToolsetResolution{Tools: []MCPToolsetTool{}, Drifted: []MCPDriftedTool{}, Invalid: []MCPDriftedTool{}, Missing: []MCPDriftedTool{}}
		var (
			toolsByAlias   map[string]int
			driftedAliases map[string]struct{}
			invalidAliases map[string]struct{}
			missingAliases map[string]struct{}
		)
		for _, pin := range revision.Definition.Toolset.Tools {
			drifted := MCPDriftedTool{
				Alias: pin.Alias, Name: pin.Name, ServerID: pin.ServerID,
				ServerRevisionID: pin.RevisionID, CatalogDigest: pin.CatalogDigest,
			}
			server, ok := byID[pin.ServerID]
			if !ok || server.ProjectID != revision.ProjectID {
				resolution.Missing = append(resolution.Missing, drifted)
				if missingAliases == nil {
					missingAliases = map[string]struct{}{}
				}
				missingAliases[pin.Alias] = struct{}{}
				continue
			}
			if server.RevisionID != pin.RevisionID || server.Digest != pin.CatalogDigest {
				resolution.Drifted = append(resolution.Drifted, drifted)
				if driftedAliases == nil {
					driftedAliases = map[string]struct{}{}
				}
				driftedAliases[pin.Alias] = struct{}{}
				continue
			}
			index := slices.IndexFunc(server.Tools, func(tool MCPTool) bool { return tool.Name == pin.Name })
			if index < 0 {
				resolution.Drifted = append(resolution.Drifted, drifted)
				if driftedAliases == nil {
					driftedAliases = map[string]struct{}{}
				}
				driftedAliases[pin.Alias] = struct{}{}
				continue
			}
			catalog := server.Tools[index]
			key := pin.ServerID + "\x00" + pin.Name
			schema, cached := compiled[key]
			if !cached {
				var err error
				schema, err = compileMCPSchema(catalog.InputSchema)
				compiled[key] = schema
				if err != nil {
					resolution.Invalid = append(resolution.Invalid, drifted)
					if invalidAliases == nil {
						invalidAliases = map[string]struct{}{}
					}
					invalidAliases[pin.Alias] = struct{}{}
					continue
				}
			}
			if schema == nil {
				resolution.Invalid = append(resolution.Invalid, drifted)
				if invalidAliases == nil {
					invalidAliases = map[string]struct{}{}
				}
				invalidAliases[pin.Alias] = struct{}{}
				continue
			}
			effective := EffectiveToolLimits(server.CallsPerMinute, server.MaxConcurrency, server.PerKeyCallsPerMinute, server.PerKeyMaxConcurrency)
			price := ptr.Clone(server.UnitPrice)
			if toolPrice, ok := server.ToolPrices[pin.Name]; ok {
				price = &toolPrice
			}
			var openAPI *CompiledMCPOpenAPIBinding
			if server.OpenAPI != nil {
				var ok bool
				openAPI, ok = compiledOpenAPI[server.ID]
				if !ok {
					openAPI = compileMCPOpenAPIBinding(server.OpenAPI)
					if u, err := url.Parse(server.Endpoint); err == nil {
						// A catalog that fails to compile stays nil, so
						// verification retries it and reports the failure.
						openAPI.catalog, _ = openAPI.compileCatalog(strings.TrimRight(u.String(), "/"))
					}
					compiledOpenAPI[server.ID] = openAPI
				}
			}
			toolIndex := len(resolution.Tools)
			resolution.Tools = append(resolution.Tools, MCPToolsetTool{
				Classification: pin.Classification,
				Alias:          pin.Alias, Name: pin.Name, Description: catalog.Description,
				InputSchema: slices.Clone(catalog.InputSchema), ServerID: pin.ServerID,
				ServerRevisionID: pin.RevisionID, CatalogDigest: pin.CatalogDigest, Endpoint: server.Endpoint, Transport: server.Transport.OrDefault(),
				Delegation: server.Delegation.Clone(), CredentialID: ptr.Clone(server.CredentialID), UnitPrice: price, OAuth: server.OAuth.Clone(), Stdio: server.Stdio.Clone(), OpenAPI: openAPI,
				CallsPerMinute:       effective.CallsPerMinute,
				MaxConcurrency:       effective.MaxConcurrency,
				PerKeyCallsPerMinute: effective.PerKeyCallsPerMinute,
				PerKeyMaxConcurrency: effective.PerKeyMaxConcurrency,
				schema:               schema,
			})
			if toolsByAlias == nil {
				toolsByAlias = make(map[string]int, len(revision.Definition.Toolset.Tools))
			}
			if _, exists := toolsByAlias[pin.Alias]; !exists {
				toolsByAlias[pin.Alias] = toolIndex
			}
		}
		s.artifacts.mcpTools[revision.ID] = compiledMCPToolset{
			resolution:     resolution,
			toolsByAlias:   toolsByAlias,
			driftedAliases: driftedAliases,
			invalidAliases: invalidAliases,
			missingAliases: missingAliases,
		}
	}
}

func cloneMCPToolsetTool(tool MCPToolsetTool) MCPToolsetTool {
	return MCPToolsetTool{
		Classification:       tool.Classification,
		Alias:                tool.Alias,
		Name:                 tool.Name,
		Description:          tool.Description,
		InputSchema:          slices.Clone(tool.InputSchema),
		ServerID:             tool.ServerID,
		ServerRevisionID:     tool.ServerRevisionID,
		CatalogDigest:        tool.CatalogDigest,
		Endpoint:             tool.Endpoint,
		Transport:            tool.Transport,
		UnitPrice:            ptr.Clone(tool.UnitPrice),
		CredentialID:         ptr.Clone(tool.CredentialID),
		OAuth:                tool.OAuth.Clone(),
		Delegation:           tool.Delegation.Clone(),
		Stdio:                tool.Stdio.Clone(),
		OpenAPI:              tool.OpenAPI,
		CallsPerMinute:       tool.CallsPerMinute,
		MaxConcurrency:       tool.MaxConcurrency,
		PerKeyCallsPerMinute: tool.PerKeyCallsPerMinute,
		PerKeyMaxConcurrency: tool.PerKeyMaxConcurrency,
		schema:               tool.schema,
	}
}

func (s *Snapshot) MCPToolset(revisionID string) (MCPToolsetResolution, bool) {
	if s == nil {
		return MCPToolsetResolution{}, false
	}
	entry, ok := s.artifacts.mcpTools[revisionID]
	if !ok {
		return MCPToolsetResolution{}, false
	}
	var tools []MCPToolsetTool
	if len(entry.resolution.Tools) > 0 {
		tools = make([]MCPToolsetTool, len(entry.resolution.Tools))
		for i, tool := range entry.resolution.Tools {
			tools[i] = cloneMCPToolsetTool(tool)
		}
	}
	return MCPToolsetResolution{
		Tools:   tools,
		Drifted: slices.Clone(entry.resolution.Drifted),
		Invalid: slices.Clone(entry.resolution.Invalid),
		Missing: slices.Clone(entry.resolution.Missing),
	}, true
}

func (s *Snapshot) MCPToolsetSummary(revisionID string) (MCPToolsetSummary, bool) {
	if s == nil {
		return MCPToolsetSummary{}, false
	}
	entry, ok := s.artifacts.mcpTools[revisionID]
	if !ok {
		return MCPToolsetSummary{}, false
	}
	return MCPToolsetSummary{
		ToolCount:    len(entry.resolution.Tools),
		DriftedCount: len(entry.resolution.Drifted),
		InvalidCount: len(entry.resolution.Invalid),
		MissingCount: len(entry.resolution.Missing),
	}, true
}

func (s *Snapshot) MCPToolsetLookup(revisionID, alias string) (MCPToolsetTool, MCPToolsetLookupStatus, bool) {
	if s == nil {
		return MCPToolsetTool{}, MCPToolsetLookupNotFound, false
	}
	entry, ok := s.artifacts.mcpTools[revisionID]
	if !ok {
		return MCPToolsetTool{}, MCPToolsetLookupNotFound, false
	}
	if idx, found := entry.toolsByAlias[alias]; found {
		return cloneMCPToolsetTool(entry.resolution.Tools[idx]), MCPToolsetLookupFound, true
	}
	if _, found := entry.driftedAliases[alias]; found {
		return MCPToolsetTool{}, MCPToolsetLookupDrifted, true
	}
	if _, found := entry.invalidAliases[alias]; found {
		return MCPToolsetTool{}, MCPToolsetLookupInvalid, true
	}
	if _, found := entry.missingAliases[alias]; found {
		return MCPToolsetTool{}, MCPToolsetLookupMissing, true
	}
	return MCPToolsetTool{}, MCPToolsetLookupNotFound, true
}
