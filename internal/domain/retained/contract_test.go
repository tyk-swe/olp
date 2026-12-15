package retained

import (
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
