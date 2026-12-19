package retained

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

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
