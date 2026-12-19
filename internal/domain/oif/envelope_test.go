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
