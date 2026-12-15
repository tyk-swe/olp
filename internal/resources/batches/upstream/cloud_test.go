package upstream

import (
	"errors"
	"testing"
)

func TestParseVertexLineClassifiesNullResponseAsProviderConflict(t *testing.T) {
	t.Parallel()
	_, err := parseVertexLine(
		[]byte(`{"response":null}`),
		gcsObject{Name: "predictions.jsonl", Generation: "1"},
		1,
		"gemini-2.5-flash",
	)
	if !errors.Is(err, ErrProviderConflict) {
		t.Fatalf("parseVertexLine err = %v, want %v", err, ErrProviderConflict)
	}
}
