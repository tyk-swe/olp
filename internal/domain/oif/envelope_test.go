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
	if _, err := prepareIdentity(changed, d, nil, nil); err == nil {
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

func TestApplyNestedChanges(t *testing.T) {
	t.Parallel()
	doc := envelopeDocument(t, `{"z":[ { "keep": 1e2 },{"a/b":0,"drop":1},[]],"z!":false}`)
	got, err := ApplySorted(doc, []Change{
		{Pointer: "/z/1/a~1b", Value: `{"added":[1,2,3]}`, Origin: ExplicitTransform, Reason: "replace"},
		{Pointer: "/z/1/drop", Remove: true, Origin: ExplicitTransform, Reason: "remove"},
		{Pointer: "/z/1/~0", Value: "true", Origin: ExplicitTransform, Reason: "add"},
		{Pointer: "/z!", Value: "null", Origin: ExplicitTransform, Reason: "replace sibling"},
		{Pointer: "/a", Value: `[{"next":[4,5]}]`, Origin: ExplicitTransform, Reason: "add sibling"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"a":[{"next":[4,5]}],"z":[{ "keep": 1e2 },{"a/b":{"added":[1,2,3]},"~":true},[]],"z!":null}`
	if got.Raw() != want {
		t.Fatalf("got %s, want %s", got.Raw(), want)
	}
	for path, text := range map[string]string{"/z/0/keep": "1e2", "/z/1/a~1b/added/2": "3", "/z/1/~0": "true", "/z/2": "[]", "/a/0/next/1": "5"} {
		if value, ok := got.Lookup(path); !ok || value.Raw() != text {
			t.Errorf("lookup %q = %q, want %q", path, value.Raw(), text)
		}
	}
}

func TestSubdocumentRebasesChildOffsets(t *testing.T) {
	t.Parallel()
	parent := envelopeDocument(t, `{"prefix":"Å","body":{ "items":[{"key":"value"}] },"ignored":1}`)
	body, _ := parent.Lookup("/body")
	sub, err := body.Subdocument()
	if err != nil || sub.Raw() != body.Raw() || sub.Limits() != parent.Limits() {
		t.Fatalf("subdocument %q, error %v", sub.Raw(), err)
	}
	value, ok := sub.Lookup("/items/0/key")
	start, end := value.Bounds()
	if !ok || sub.Raw()[start:end] != `"value"` {
		t.Fatalf("bad offsets %d/%d", start, end)
	}
	patched, err := Apply(sub, []Change{{Pointer: "/items/0/key", Value: `"edited"`, Origin: ExplicitTransform, Reason: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	updated, _ := patched.Lookup("/items/0/key")
	if updated.Raw() != `"edited"` || parent.Raw() != `{"prefix":"Å","body":{ "items":[{"key":"value"}] },"ignored":1}` {
		t.Fatalf("patch = %s, source = %s", patched.Raw(), parent.Raw())
	}
}
