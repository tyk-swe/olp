package operations_test

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func dialect(id string) operations.Dialect {
	return operations.Dialect{
		Identity: oif.Identity{ID: id, Revision: "1"}, Operation: oif.Identity{ID: "read", Revision: "1"},
		Surface: id, Label: id, Evidence: "fixture", Address: operations.Address{RelativePath: "read"},
		Request: func(oif.Request) (oif.View, error) { return nil, nil },
		Result:  func(oif.Request, oif.Result) (oif.View, error) { return nil, nil },
		Probe:   func(string) []byte { return []byte("{}") },
	}
}

func registeredPair() (operations.Dialect, operations.Dialect, operations.Mapping) {
	a, b := dialect("alpha"), dialect("beta")
	m := operations.Mapping{Source: a.Identity, Target: b.Identity, Evidence: "fixture",
		Lower:   func(r oif.Request, _ oif.View) (oif.Document, []oif.Provenance, error) { return r.Document(), nil, nil },
		Project: func(_ oif.Request, r oif.Result, _ oif.View, _ string) (oif.Document, error) { return r.Source(), nil },
	}
	return a, b, m
}

func TestRegistrySelectsOnlyQualifiedDirections(t *testing.T) {
	t.Parallel()
	a, b, m := registeredPair()
	r, err := operations.NewRegistry([]operations.Dialect{b, a}, []operations.Mapping{m})
	if err != nil {
		t.Fatal(err)
	}
	if r.SupportsTarget(a.Identity, b.Surface, "unary") {
		t.Fatal("reverse mapping admitted")
	}
	source, ok := r.Lookup(m.Source.ID, m.Source.Revision)
	if !ok || source.TransportKind() != operations.TransportJSON || !r.HasOperation(source.Operation.ID) || !r.Supports(source.Operation.ID, source.Surface, "unary") {
		t.Fatal("missing source dialect")
	}
	if _, ok := r.Mapping(m.Source, m.Target); !ok || !r.SupportsTarget(m.Target, source.Surface, "unary") || !r.SupportsTarget(m.Target, "native", "unary") {
		t.Fatal("qualified mapping unavailable")
	}
	if _, ok := r.Mapping(m.Target, m.Source); ok || r.SupportsTarget(m.Target, source.Surface, "streaming") ||
		r.SupportsTarget(m.Target, "other", "unary") || r.Supports(source.Operation.ID, source.Surface, "async") {
		t.Fatal("unsupported route admitted")
	}
	if _, ok := r.Lookup(m.Source.ID, "other"); ok {
		t.Fatal("revision ignored")
	}
}

func TestRegistryRejectsIncompleteContracts(t *testing.T) {
	t.Parallel()
	a, b, m := registeredPair()
	ds := []operations.Dialect{a, b}
	for _, name := range []string{"label", "revision", "no address", "ambiguous address", "missing query", "missing poll", "missing result", "no evidence"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := dialect("test")
			switch name {
			case "label":
				d.Identity.ID = "1bad"
			case "revision":
				d.Operation.Revision = ""
			case "no address":
				d.Address = operations.Address{}
			case "ambiguous address":
				d.Address.FamilyPath = "read"
			case "missing query":
				d.Transport = operations.QueryTransport{}
			case "missing poll":
				d.Transport = operations.PollTransport{Wire: func(oif.View) (operations.WireRequest, error) { return operations.WireRequest{}, nil }}
			case "missing result":
				d.Result = nil
			case "no evidence":
				d.Evidence = ""
			}
			if _, err := operations.NewRegistry([]operations.Dialect{d}, nil); err == nil {
				t.Fatal("invalid dialect registered")
			}
		})
	}
	other := b
	other.Operation.ID = "other"
	incomplete := m
	incomplete.Project = nil
	for _, tc := range []struct {
		dialects []operations.Dialect
		mappings []operations.Mapping
	}{
		{[]operations.Dialect{a, a}, nil},
		{[]operations.Dialect{a}, []operations.Mapping{m}},
		{[]operations.Dialect{a, other}, []operations.Mapping{m}},
		{ds, []operations.Mapping{incomplete}},
		{ds, []operations.Mapping{m, m}},
	} {
		if _, err := operations.NewRegistry(tc.dialects, tc.mappings); err == nil {
			t.Errorf("accepted %d dialects and %d mappings", len(tc.dialects), len(tc.mappings))
		}
	}
	if !operations.ValidLabel(strings.Repeat("a", 96)) || operations.ValidLabel(strings.Repeat("a", 97)) {
		t.Fatal("incorrect label bound")
	}
}

func TestRegistryIsolatesSchemas(t *testing.T) {
	t.Parallel()
	d := dialect("test")
	d.RequestSchema = []byte("{}")
	d.ResultSchema = []byte("[]")
	d.Defaults = map[string]operations.Field{"flag": {Schema: []byte("true")}}
	r, err := operations.NewRegistry([]operations.Dialect{d}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lookup, ok := r.Lookup(d.Identity.ID, d.Identity.Revision)
	if !ok {
		t.Fatal("missing dialect")
	}
	for _, copy := range []operations.Dialect{d, lookup, r.Dialects()[0]} {
		copy.RequestSchema[0] = 'x'
		copy.ResultSchema[0] = 'x'
		copy.Defaults["flag"].Schema[0] = 'x'
		delete(copy.Defaults, "flag")
		got, _ := r.Lookup(d.Identity.ID, d.Identity.Revision)
		if string(got.RequestSchema) != "{}" || string(got.ResultSchema) != "[]" || string(got.Defaults["flag"].Schema) != "true" {
			t.Fatal("registry schemas changed")
		}
	}
}
