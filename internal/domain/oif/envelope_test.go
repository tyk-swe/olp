package oif

import (
	"slices"
	"testing"
)

func envelopeDocument(t *testing.T, raw string) Document {
	t.Helper()
	doc, err := ParseJSONString(raw, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestIdentityRulesOnlyAuthorizeMatchingArrayItems(t *testing.T) {
	t.Parallel()
	d := Descriptor{Operation: Identity{"read", "1"}, Dialect: Identity{"wire", "1"}}
	ops := []Operation{{d.Operation}}
	binding := Binding{
		Dialect:       d.Dialect,
		Operation:     d.Operation,
		IdentityRules: []IdentityRule{{Pointer: "/files/*/id", Origin: ResourceBinding, Kind: String, Validate: func(before, after Value) bool { return before.Raw() == `"local"` && after.Raw() != `""` }}},
	}
	reg, err := NewRegistry(ops, []Binding{binding})
	if err != nil {
		t.Fatal(err)
	}
	binding.IdentityRules[0].Pointer = "/other"
	b, err := reg.Binding(d.Dialect, d.Operation)
	if err != nil {
		t.Fatal(err)
	}
	b.IdentityRules[0].Origin = Caller
	request, err := NewRequest(d, envelopeDocument(t, `{"files":[{"id":"local"},{"id":"other"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	change := Change{Reason: "binding", Pointer: "/files/0/id", Origin: ResourceBinding, Value: `"remote"`}
	got, err := reg.PrepareIdentity(request, d, []Change{change})
	if err != nil || !got.Identity() ||
		got.Document().Raw() != `{"files":[{"id":"remote"},{"id":"other"}]}` || !slices.Equal(got.Provenance(), []Provenance{{change.Pointer, change.Origin, "binding"}}) {
		t.Fatalf("identity %s, %v", got.Document().Raw(), err)
	}
	for _, bad := range []Change{
		{Reason: "binding", Pointer: change.Pointer, Origin: Caller, Value: change.Value},
		{Reason: "binding", Pointer: change.Pointer, Origin: change.Origin, Value: "42"},
		{Reason: "binding", Pointer: change.Pointer, Origin: change.Origin, Value: `""`},
		{Reason: "binding", Pointer: change.Pointer, Origin: change.Origin, Value: change.Value, Remove: true},
		{Reason: "binding", Pointer: "/files/1/id", Origin: change.Origin, Value: change.Value},
		{Reason: "binding", Pointer: "/files/00/id", Origin: change.Origin, Value: change.Value},
		{Reason: "binding", Pointer: "/files/2/id", Origin: change.Origin, Value: change.Value},
	} {
		if _, err := reg.PrepareIdentity(request, d, []Change{bad}); err == nil {
			t.Errorf("allowed %+v", bad)
		}
	}
	object, err := NewRequest(d, envelopeDocument(t, `{"files":{"0":{"id":"local"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.PrepareIdentity(object, d, []Change{change}); err == nil {
		t.Fatal("wildcard matched object key")
	}
	if _, err := PrepareIdentity(request, d, []Change{change}); err == nil {
		t.Fatal("origin alone authorized edit")
	}
}

func TestRegistryRequiresUniqueRevisionedBindings(t *testing.T) {
	t.Parallel()
	op := Operation{Identity{"read", "1"}}
	b := Binding{Operation: op.Identity, Dialect: Identity{"wire", "1"}}
	for _, tc := range []struct {
		ops      []Operation
		bindings []Binding
	}{
		{[]Operation{{Identity{ID: "read"}}}, nil}, {[]Operation{op, op}, nil}, {nil, []Binding{b}},
		{[]Operation{op}, []Binding{b, b}},
		{[]Operation{op}, []Binding{{Operation: op.Identity, Dialect: Identity{ID: "wire"}}}},
		{[]Operation{op}, []Binding{{Operation: op.Identity, Dialect: b.Dialect, IdentityRules: []IdentityRule{{Origin: ExplicitTransform}}}}},
	} {
		if _, err := NewRegistry(tc.ops, tc.bindings); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
}

func TestOverlayHistoryAndDescriptorIsolation(t *testing.T) {
	t.Parallel()
	d := Descriptor{Operation: Identity{"read", "1"}, Dialect: Identity{"wire", "1"}, Execution: Execution{Effects: []string{"read"}}, Resources: []Resource{{ID: "file"}}}
	doc := envelopeDocument(t, `{"a/b~":false,"remove":1}`)
	req, err := NewRequest(d, doc)
	if err != nil {
		t.Fatal(err)
	}
	result, err := NewResult(d, doc, Complete)
	if err != nil {
		t.Fatal(err)
	}
	event, err := NewEvent(d, doc, "part", 1)
	if err != nil {
		t.Fatal(err)
	}
	d.Execution.Effects[0] = "write"
	d.Resources[0].ID = "other"
	for _, read := range []func() Descriptor{req.Descriptor, result.Descriptor, event.Descriptor} {
		view := read()
		view.Execution.Effects[0] = "changed"
		view.Resources[0].ID = "changed"
		if got := read(); got.Execution.Effects[0] != "read" || got.Resources[0].ID != "file" {
			t.Errorf("descriptor changed %+v", got)
		}
	}
	path := Pointer("", "a/b~")
	changed, err := req.WithChanges(Change{Reason: "binding", Pointer: path, Value: "null", Origin: ModelDefault}, Change{Reason: "binding", Pointer: "/remove", Remove: true, Origin: ExplicitTransform})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]Presence{path: ExplicitNull, "/remove": Missing} {
		v, _ := changed.Document().Lookup(key)
		original, _ := changed.Source().Lookup(key)
		if v.Presence() != want || original.Presence() != Present || req.Document().Raw() != doc.Raw() {
			t.Errorf("unexpected overlay at %q", key)
		}
	}
	if _, err := PrepareIdentity(changed, d, nil); err == nil {
		t.Fatal("existing edits bypassed identity checks")
	}
	prepared, err := PrepareDestination(changed, d, changed.Document(), QualifiedMapping, "mapped")
	if err != nil {
		t.Fatal(err)
	}
	prepared.Provenance()[0].Origin = Caller
	changed.Provenance()[0].Origin = Caller
	if prepared.Identity() ||
		!slices.Equal(prepared.Provenance(), []Provenance{{path, ModelDefault, "binding"}, {"/remove", ExplicitTransform, "binding"}, {"", QualifiedMapping, "mapped"}}) || changed.Provenance()[0].Origin != ModelDefault {
		t.Fatal(prepared.Provenance())
	}
}

func TestApplyRejectsAmbiguousOrUnboundedChangesAtomically(t *testing.T) {
	t.Parallel()
	const raw = `{"a":[1]}`
	doc, err := ParseJSONString(raw, Limits{MaxBytes: len(raw), MaxNodes: 3})
	if err != nil {
		t.Fatal(err)
	}
	replace := func(path, value string) Change {
		return Change{Pointer: path, Value: value, Origin: ExplicitTransform, Reason: "replace"}
	}
	item := replace("/a/0", "2")
	if got, err := Apply(doc, []Change{item}); err != nil || got.Raw() != `{"a":[2]}` {
		t.Fatalf("at limit %s %v", got.Raw(), err)
	}
	for _, changes := range [][]Change{
		{item, item}, {item, replace("/a", "[]")}, {replace("/a", "[]"), item},
		{replace("/a/1", "3")}, {replace("/a/0", "12")}, {replace("/a~2", "3")},
		{{Pointer: "/a/0", Remove: true, Origin: ExplicitTransform, Reason: "remove"}},
		{{Pointer: "/a/0", Value: "2", Origin: ExplicitTransform}},
	} {
		if result, err := Apply(doc, changes); err == nil || result.Valid() || doc.Raw() != raw {
			t.Errorf("non-atomic changes %+v, got %s", changes, result.Raw())
		}
	}
}

func TestBlobReferenceRequiresCompleteStagedIdentity(t *testing.T) {
	t.Parallel()
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ref, err := NewBlobReference("asset", digest, "image/png", 0)
	if err != nil || !ref.Valid() || ref.ID() != "asset" || ref.Size() != 0 || ref.Digest() != digest {
		t.Fatal("empty staged file rejected", err)
	}
	for _, tc := range []struct {
		id, hash, kind string
		size           int64
	}{
		{"", digest, "image/png", 1}, {"asset", digest[:62], "image/png", 1}, {"asset", "xx" + digest[2:], "image/png", 1}, {"asset", digest, "", 1}, {"asset", digest, "image/png", -1},
	} {
		if ref, err := NewBlobReference(tc.id, tc.hash, tc.kind, tc.size); err == nil || ref.Valid() {
			t.Errorf("accepted %+v", tc)
		}
	}
}
