//go:build !wasip1

package oif

import "testing"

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
