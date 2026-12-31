package upstream

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/tyk-swe/olp/internal/routing"
)

type fakeUpstream struct {
	pages    map[string]ToolList
	protocol string
	err      error
}

func (f fakeUpstream) Protocol() string           { return f.protocol }
func (f fakeUpstream) Capabilities() Capabilities { return Capabilities{Tools: true} }
func (f fakeUpstream) ListTools(_ context.Context, cursor string) (ToolList, error) {
	if f.err != nil {
		return ToolList{}, f.err
	}
	page, ok := f.pages[cursor]
	if !ok {
		return ToolList{}, errors.New("unknown cursor")
	}
	return page, nil
}
func (f fakeUpstream) CallTool(context.Context, string, json.RawMessage) (ToolResult, error) {
	return ToolResult{}, errors.New("certification must not invoke tools")
}
func (f fakeUpstream) ListResources(context.Context, string) (ResourceList, error) {
	return ResourceList{}, ErrTransport
}
func (f fakeUpstream) ListResourceTemplates(context.Context, string) (ResourceTemplateList, error) {
	return ResourceTemplateList{}, ErrTransport
}
func (f fakeUpstream) ReadResource(context.Context, string) (ReadResourceResult, error) {
	return ReadResourceResult{}, ErrTransport
}
func (f fakeUpstream) ListPrompts(context.Context, string) (PromptList, error) {
	return PromptList{}, ErrTransport
}
func (f fakeUpstream) GetPrompt(context.Context, string, map[string]string) (GetPromptResult, error) {
	return GetPromptResult{}, ErrTransport
}
func (f fakeUpstream) ListChanged() bool     { return false }
func (f fakeUpstream) Close(context.Context) {}

func listedTool(name string) ListedTool {
	return ListedTool{Name: name, Description: "does " + name, InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}
}

func singlePageUpstream(tools ...ListedTool) fakeUpstream {
	return fakeUpstream{protocol: "2025-11-25", pages: map[string]ToolList{"": {Tools: tools}}}
}

func TestCertifyCatalogRejections(t *testing.T) {
	credential := []byte("secret-bearer")
	many := make([]ListedTool, 0, 129)
	for i := range 129 {
		many = append(many, listedTool(fmt.Sprintf("tool-%d", i)))
	}
	reflectedInSchema := ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","default":"secret-bearer"}}}`)}
	escapedInSchema := ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","default":"secret\u002dbearer"}}}`)}
	cases := []struct {
		name       string
		upstream   fakeUpstream
		credential []byte
	}{
		{"list error", fakeUpstream{err: errors.New("down")}, nil},
		{"list rpc error", fakeUpstream{err: &RPCError{Code: -32601, Message: "method not found"}}, nil},
		{"missing tool list", fakeUpstream{pages: map[string]ToolList{"": {}}}, nil},
		{"duplicate names", singlePageUpstream(listedTool("alpha"), listedTool("alpha")), nil},
		{"invalid tool name", singlePageUpstream(listedTool("bad name!")), nil},
		{"too many tools", singlePageUpstream(many...), nil},
		{"non-object schema", singlePageUpstream(ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"array"}`)}), nil},
		{"cursor cycle", fakeUpstream{pages: map[string]ToolList{
			"":     {Tools: []ListedTool{listedTool("one")}, NextCursor: "loop"},
			"loop": {Tools: []ListedTool{}, NextCursor: "loop"},
		}}, nil},
		{"credential in description", singlePageUpstream(ListedTool{Name: "alpha", Description: "uses secret-bearer", InputSchema: json.RawMessage(`{"type":"object"}`)}), credential},
		{"credential in schema bytes", singlePageUpstream(reflectedInSchema), credential},
		{"escaped credential in schema", singlePageUpstream(escapedInSchema), credential},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CertifyCatalog(context.Background(), tc.upstream, tc.credential); !errors.Is(err, ErrCertification) {
				t.Fatalf("CertifyCatalog err = %v, want ErrCertification", err)
			}
		})
	}
}

func TestCertifyCatalogAllowsEmptyCatalog(t *testing.T) {
	empty := fakeUpstream{protocol: "2025-11-25", pages: map[string]ToolList{"": {Tools: []ListedTool{}}}}
	catalog, err := CertifyCatalog(context.Background(), empty, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog: %v", err)
	}
	if len(catalog.Tools) != 0 || catalog.Digest == "" {
		t.Fatalf("catalog = %+v", catalog)
	}
}

func TestValidateSchemaAcceptsObjectSchema(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)
	if err := validateSchema(schema); err != nil {
		t.Fatalf("validateSchema rejected a valid object schema: %v", err)
	}
}

func TestValidateSchemaRejectsNonObjectSchema(t *testing.T) {
	for _, schema := range []string{
		`{"type":"string"}`,
		`{"properties":{}}`,
		`["object"]`,
		`not json`,
	} {
		if err := validateSchema(json.RawMessage(schema)); err == nil {
			t.Errorf("validateSchema accepted %s", schema)
		}
	}
}

func TestValidateSchemaRejectsRemoteReference(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"https://example.com/schema.json"}}}`)
	if err := validateSchema(schema); err == nil {
		t.Fatal("validateSchema accepted a schema that needs a remote reference")
	}
}

func TestReflectsCredentialFindsNestedSecrets(t *testing.T) {
	const credential = "bearer-token-value"
	cases := []struct {
		value any
		want  bool
	}{
		{"plain text", false},
		{"prefix " + credential + " suffix", true},
		{[]any{"safe", map[string]any{"default": credential}}, true},
		{map[string]any{credential: "safe"}, true},
		{map[string]any{"outer": []any{map[string]any{"inner": "safe"}}}, false},
		{nil, false},
		{42, false},
	}
	for _, tc := range cases {
		if got := reflectsCredential(tc.value, credential); got != tc.want {
			t.Errorf("reflectsCredential(%v) = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func referenceCatalogDigest(t *testing.T, listed []ListedTool) string {
	t.Helper()
	tools := make([]routing.MCPTool, 0, len(listed))
	for _, lt := range listed {
		val, err := jsonschema.UnmarshalJSON(bytes.NewReader(lt.InputSchema))
		if err != nil {
			t.Fatalf("reference unmarshal %s: %v", lt.Name, err)
		}
		input, err := json.Marshal(val)
		if err != nil {
			t.Fatalf("reference marshal %s: %v", lt.Name, err)
		}
		tools = append(tools, routing.MCPTool{Name: lt.Name, Description: lt.Description, InputSchema: input})
	}
	slices.SortFunc(tools, func(a, b routing.MCPTool) int { return cmp.Compare(a.Name, b.Name) })
	encoded, err := json.Marshal(tools)
	if err != nil {
		t.Fatalf("reference marshal tools: %v", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func TestVerifyCatalogDigestMatchesReferenceAndSkipsSchemaCompile(t *testing.T) {
	tools := []ListedTool{
		{
			Name:        "zeta",
			Description: "handles <html & unicode \u2028>",
			InputSchema: json.RawMessage(`{
				"required": ["id"],
				"properties": {
					"precision": {"type": "number", "const": 9007199254740993, "minimum": 1.00},
					"html": {"type": "string", "default": "a<b&c>d\u002dx"},
					"id": {"type": "string"}
				},
				"type": "object"
			}`),
		},
		{
			Name:        "alpha",
			Description: "first tool",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"nested":{"type":"array","items":{"type":"boolean"}}}}`),
		},
	}
	peer := fakeUpstream{
		protocol: "2025-11-25",
		pages: map[string]ToolList{
			"":   {Tools: tools[:1], NextCursor: "p2"},
			"p2": {Tools: tools[1:]},
		},
	}

	wantDigest := referenceCatalogDigest(t, tools)
	catalog, err := CertifyCatalog(context.Background(), peer, []byte("unrelated-token"))
	if err != nil {
		t.Fatalf("CertifyCatalog: %v", err)
	}
	if catalog.Digest != wantDigest {
		t.Fatalf("CertifyCatalog digest = %q, want reference %q", catalog.Digest, wantDigest)
	}

	before := routing.ToolSchemaCompileCount()
	if err := VerifyCatalogDigest(context.Background(), peer, []byte("unrelated-token"), wantDigest); err != nil {
		t.Fatalf("VerifyCatalogDigest: %v", err)
	}
	if after := routing.ToolSchemaCompileCount(); after != before {
		t.Fatalf("VerifyCatalogDigest compiled %d schemas on matching pinned digest, want 0", after-before)
	}
}

func TestVerifyCatalogDigestClassifiesDriftInvalidAndCredentialReflection(t *testing.T) {
	credential := []byte("secret-bearer")
	basePeer := singlePageUpstream(listedTool("alpha"))
	baseCatalog, err := CertifyCatalog(context.Background(), basePeer, nil)
	if err != nil {
		t.Fatalf("CertifyCatalog: %v", err)
	}

	t.Run("drifted valid catalog returns ErrCatalogDrifted", func(t *testing.T) {
		driftedPeer := singlePageUpstream(listedTool("alpha"), listedTool("beta"))
		before := routing.ToolSchemaCompileCount()
		err := VerifyCatalogDigest(context.Background(), driftedPeer, nil, baseCatalog.Digest)
		if !errors.Is(err, ErrCatalogDrifted) {
			t.Fatalf("VerifyCatalogDigest err = %v, want ErrCatalogDrifted", err)
		}
		if after := routing.ToolSchemaCompileCount(); after <= before {
			t.Fatalf("expected fallback schema compilation on drift mismatch")
		}
	})

	t.Run("invalid json schema on mismatch returns ErrCertification", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			schema string
		}{
			{"remote ref", `{"type":"object","properties":{"x":{"$ref":"https://example.com/schema.json"}}}`},
			{"invalid required type", `{"type":"object","required":123}`},
			{"duplicate keys", `{"type":"object","properties":{},"properties":{}}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				invalidPeer := singlePageUpstream(ListedTool{Name: "alpha", InputSchema: json.RawMessage(tc.schema)})
				err := VerifyCatalogDigest(context.Background(), invalidPeer, nil, baseCatalog.Digest)
				if !errors.Is(err, ErrCertification) {
					t.Fatalf("VerifyCatalogDigest(%s) err = %v, want ErrCertification", tc.name, err)
				}
			})
		}
	})

	t.Run("credential reflection rejected even if digest matches", func(t *testing.T) {
		cases := []struct {
			name string
			tool ListedTool
		}{
			{"description", ListedTool{Name: "alpha", Description: "uses secret-bearer", InputSchema: json.RawMessage(`{"type":"object"}`)}},
			{"raw schema", ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","default":"secret-bearer"}}}`)}},
			{"escaped value", ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string","default":"secret\u002dbearer"}}}`)}},
			{"escaped key", ListedTool{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"secret\u002dbearer":{"type":"string"}}}`)}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				peer := singlePageUpstream(tc.tool)
				pinned, err := CertifyCatalog(context.Background(), peer, nil)
				if err != nil {
					t.Fatalf("CertifyCatalog(nil): %v", err)
				}
				if err := VerifyCatalogDigest(context.Background(), peer, credential, pinned.Digest); !errors.Is(err, ErrCertification) {
					t.Fatalf("VerifyCatalogDigest err = %v, want ErrCertification", err)
				}
			})
		}
	})
}

func benchmarkStandardTools(n int) fakeUpstream {
	tools := make([]ListedTool, n)
	for i := range n {
		tools[i] = ListedTool{
			Name:        fmt.Sprintf("tool_%03d", i),
			Description: fmt.Sprintf("Performs operation %d with structured parameters", i),
			InputSchema: json.RawMessage(fmt.Sprintf(
				`{"type":"object","properties":{"id":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":100},"tags":{"type":"array","items":{"type":"string"}},"filter":{"type":"object","properties":{"status":{"type":"string","enum":["open","closed"]},"owner":{"type":"string"}}}},"required":["id"]}`,
			)),
		}
	}
	return singlePageUpstream(tools...)
}

func benchmarkOpenAPIBinding(n int) *routing.MCPOpenAPIBinding {
	ops := make([]routing.MCPOpenAPIOperation, n)
	for i := range n {
		ops[i] = routing.MCPOpenAPIOperation{
			ToolName:      fmt.Sprintf("op_%03d", i),
			OperationID:   fmt.Sprintf("operation_%03d", i),
			Method:        http.MethodPost,
			Path:          fmt.Sprintf("/v1/resources/%d/{id}", i),
			Description:   fmt.Sprintf("REST operation %d", i),
			InputSchema:   json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","minLength":1},"limit":{"type":"integer","minimum":1,"maximum":100},"body":{"type":"object","properties":{"name":{"type":"string"},"active":{"type":"boolean"}}}},"required":["id"]}`),
			Parameters:    []routing.MCPOpenAPIParameter{{PropertyName: "id", Name: "id", In: "path", Required: true}, {PropertyName: "limit", Name: "limit", In: "query"}},
			BodyMediaType: "application/json",
			BodyProperty:  "body",
		}
	}
	return &routing.MCPOpenAPIBinding{Operations: ops}
}

func BenchmarkCertify(b *testing.B) {
	ctx := context.Background()

	b.Run("StandardMCP128/CertifyCatalog", func(b *testing.B) {
		peer := benchmarkStandardTools(128)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := CertifyCatalog(ctx, peer, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("StandardMCP128/VerifyCatalogDigest", func(b *testing.B) {
		peer := benchmarkStandardTools(128)
		cat, err := CertifyCatalog(ctx, peer, nil)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := VerifyCatalogDigest(ctx, peer, nil, cat.Digest); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("OpenAPI1/VerifyCatalogDigest", func(b *testing.B) {
		peer, err := dialOpenAPI(testOpenAPIPolicy(), "http://127.0.0.1:8080", nil, TransportOptions{
			OpenAPI: benchmarkOpenAPIBinding(1),
			Timeout: time.Second,
		})
		if err != nil {
			b.Fatal(err)
		}
		cat, err := CertifyCatalog(ctx, peer, nil)
		if err != nil {
			b.Fatal(err)
		}
		// Warm the one-time digest cache on the transport (equivalent to snapshot precomputation).
		if err := VerifyCatalogDigest(ctx, peer, nil, cat.Digest); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := VerifyCatalogDigest(ctx, peer, nil, cat.Digest); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("OpenAPI128/CertifyCatalog", func(b *testing.B) {
		peer, err := dialOpenAPI(testOpenAPIPolicy(), "http://127.0.0.1:8080", nil, TransportOptions{
			OpenAPI: benchmarkOpenAPIBinding(128),
			Timeout: time.Second,
		})
		if err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := CertifyCatalog(ctx, peer, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("OpenAPI128/VerifyCatalogDigest", func(b *testing.B) {
		peer, err := dialOpenAPI(testOpenAPIPolicy(), "http://127.0.0.1:8080", nil, TransportOptions{
			OpenAPI: benchmarkOpenAPIBinding(128),
			Timeout: time.Second,
		})
		if err != nil {
			b.Fatal(err)
		}
		cat, err := CertifyCatalog(ctx, peer, nil)
		if err != nil {
			b.Fatal(err)
		}
		if err := VerifyCatalogDigest(ctx, peer, nil, cat.Digest); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := VerifyCatalogDigest(ctx, peer, nil, cat.Digest); err != nil {
				b.Fatal(err)
			}
		}
	})
}
