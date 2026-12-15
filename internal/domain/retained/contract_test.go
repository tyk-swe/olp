package retained

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestPreparedRewriteBindEncodesControlCharactersAsValidJSON(t *testing.T) {
	t.Parallel()
	doc, err := oif.ParseJSON([]byte(`{"file_id":"file_1"}`), oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRewrite(doc, map[string]string{"file_id": "file"})
	if err != nil {
		t.Fatal(err)
	}
	want := "upstream\x00\a\v\x7f"
	rewritten, err := prepared.Bind(func(_, _ string) (string, error) {
		return want, nil
	})
	if err != nil {
		t.Fatalf("Bind failed for control characters: %v", err)
	}
	got, ok := rewritten.Root().Lookup("file_id")
	if !ok {
		t.Fatal("missing rewritten file_id")
	}
	text, ok := got.Text()
	if !ok || text != want {
		t.Fatalf("file_id = %q (%v), want %q", text, ok, want)
	}
}

func TestRetainedRoutesInheritScopeAndAncestors(t *testing.T) {
	t.Parallel()
	families := Families()
	routes := Endpoints()
	kinds := Kinds()
	if len(families) == 0 || len(routes) == 0 {
		t.Fatal("empty registry")
	}
	for _, f := range families {
		if !Operation(f.Operation) {
			t.Errorf("unrecognized %s", f.Operation)
		}
		for _, provider := range f.Providers {
			if !Supports(provider, f.Operation, f.Surface, "unary") || Supports(provider, f.Operation, f.Surface, "stream") || Supports(provider, f.Operation, "other", "unary") {
				t.Errorf("scope mismatch for %s on %s", f.Operation, provider)
			}
		}
		if len(f.Children) == 0 {
			continue
		}
		f.Children[0].Methods[0] = "changed"
		f.Providers[0] = "changed"
	}
	nested := false
	for _, e := range Endpoints() {
		if !slices.Contains(kinds, e.Kind) || !slices.Contains(e.Methods, e.Action) || e.Action == "changed" || slices.Contains(e.Providers, "changed") {
			t.Errorf("invalid route %+v", e)
		}
		if len(e.Ancestors) != 2 {
			continue
		}
		nested = true
		if !slices.ContainsFunc(routes, func(parent Endpoint) bool {
			if parent.Kind != e.Ancestors[0] || parent.Operation != e.Operation || parent.Surface != e.Surface || !slices.Equal(parent.Providers, e.Providers) {
				return false
			}
			return slices.ContainsFunc(parent.Children, func(child Family) bool {
				path := parent.Path + "/{parent0}/" + child.Path + "/{parent1}/" + e.Path
				return child.Kind == e.Ancestors[1] && (e.Pattern == path || strings.HasPrefix(e.Pattern, path+"/{id}"))
			})
		}) {
			t.Errorf("lost ancestry %+v", e)
		}
	}
	if !nested {
		t.Fatal("missing nested routes")
	}
}

func TestRewriteResolvesOnlyTypedReferences(t *testing.T) {
	t.Parallel()
	const raw = `{"file_id":["a","b"],"nested":{"file_id":"c"},"a/b~":{"file_id":"literal"},"metadata":{"file_id":42},"payload":{"file_id":false},"tools":[{"headers":{"file_id":"header"}}],"base_environment":{"env":{"file_id":{"file_id":"d"}}}}`
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{"file_id": "file", "/nested/file_id": "asset", "/a~1b~0/file_id": Literal, "/payload": Opaque}
	prepared, err := PrepareRewrite(doc, refs)
	if err != nil {
		t.Fatal(err)
	}
	denied := errors.New("denied")
	failed, err := prepared.Bind(func(kind, id string) (string, error) {
		if id == "c" {
			return "", denied
		}
		return "partial", nil
	})
	if !errors.Is(err, denied) || failed.Valid() {
		t.Fatalf("partial rewrite %s, %v", failed.Raw(), err)
	}
	got, err := prepared.Bind(func(kind, id string) (string, error) { return kind + "-" + id, nil })
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{
		"/file_id":                              `["file-a","file-b"]`,
		"/nested/file_id":                       `"asset-c"`,
		"/a~1b~0/file_id":                       `"literal"`,
		"/tools/0/headers/file_id":              `"header"`,
		"/base_environment/env/file_id/file_id": `"file-d"`,
		"/metadata/file_id":                     "42",
		"/payload/file_id":                      "false",
	} {
		if v, ok := got.Lookup(p); !ok || v.Raw() != want {
			t.Errorf("%s got %s", p, v.Raw())
		}
	}
	if doc.Raw() != raw {
		t.Fatal("source changed")
	}
}

func TestRewriteValidatesWholeDocumentBeforeResolving(t *testing.T) {
	t.Parallel()
	for _, tail := range []string{
		`"id":""`,
		`"id":["a",null]`,
		`"literal":{}`,
		`"tools":[{"headers":{"x":1}}]`,
		`"base_environment":{"network":{"allowlist":[{"transform":[{"x":false}]}]}}`,
	} {
		doc, err := oif.ParseJSONString(`{"first":"a",`+tail+"}", oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = Rewrite(doc, map[string]string{"first": "file", "id": "file", "literal": Literal}, func(string, string) (string, error) { t.Fatal("resolved before validation"); return "", nil })
		if err == nil {
			t.Errorf("accepted %s", tail)
		}
	}
}
