package embeddings

import (
	"errors"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func codec(t *testing.T, id string) operations.Dialect {
	t.Helper()
	for _, d := range Definitions() {
		if d.Identity.ID == id {
			return d
		}
	}
	t.Fatalf("missing codec %s", id)
	return operations.Dialect{}
}

func requestFor(t *testing.T, d operations.Dialect, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{Operation: d.Operation, Dialect: d.Identity}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func checkFields(t *testing.T, doc oif.Document, want map[string]string) {
	t.Helper()
	for path, raw := range want {
		if got, ok := doc.Lookup(path); !ok || got.Raw() != raw {
			t.Errorf("%s got %s want %s in %s", path, got.Raw(), raw, doc.Raw())
		}
	}
}

func checkFailure(t *testing.T, err error, code string) {
	t.Helper()
	var failure *oif.Incompatibility
	if !errors.As(err, &failure) || failure.Code != code {
		t.Errorf("expected %s got %#v", code, err)
	}
}

func TestBatchRouteValidationAndInspection(t *testing.T) {
	t.Parallel()
	d := codec(t, "gemini-batch-embeddings")
	req := requestFor(t, d, `{"model":"route","requests":[{"model":"models/route","content":{"parts":[{"text":"one"}]}},{"content":{"parts":[{"text":"two"}]}}]}`)
	if err := d.ValidateRoute(req, "models/route"); err != nil {
		t.Fatal(err)
	}
	changed, err := req.WithChanges(oif.Change{Pointer: "/requests/0/model", Value: `"other"`, Origin: oif.IdentityBinding, Reason: "different route"})
	if err != nil {
		t.Fatal(err)
	}
	checkFailure(t, d.ValidateRoute(changed, "route"), "resource_affinity")
	changes, err := d.BindModel(req.Document(), "models/served")
	if err != nil {
		t.Fatal(err)
	}
	bound, err := req.WithChanges(changes...)
	if err != nil {
		t.Fatal(err)
	}
	checkFields(t, bound.Document(), map[string]string{"/model": `"models/served"`, "/requests/0/model": `"models/served"`})
	if _, ok := bound.Document().Lookup("/requests/1/model"); ok {
		t.Fatal("injected absent member model")
	}
	texts, err := d.InputText(bound)
	if err != nil || !slices.Equal(texts, []operations.Text{{Pointer: "/requests/0/content/parts/0/text", Value: "one"}, {Pointer: "/requests/1/content/parts/0/text", Value: "two"}}) {
		t.Fatalf("inspection %v %v", texts, err)
	}
}

func TestEmbeddingInputPolicyFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, raw string }{
		{"openai-embeddings", `{"model":"m","input":[[1,2],[3]]}`},
		{"tei-embeddings", `{"inputs":"sample","prompt_name":"server"}`},
		{"voyage-embeddings", `{"model":"m","input":"text","extension":1}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"image","images":["data:image/png;base64,YQ=="]}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"search_query","inputs":[{"content":[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"data:image/png;base64,YQ=="}}]}]}`},
	} {
		d := codec(t, tc.id)
		req := requestFor(t, d, tc.raw)
		if _, err := d.Request(req); err != nil {
			t.Fatal(err)
		}
		texts, err := d.InputText(req)
		checkFailure(t, err, "policy_conflict")
		if len(texts) > 0 {
			t.Errorf("partial coverage for %s", tc.id)
		}
	}
}

func TestEmbeddingRequestBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ id, raw string }{
		{"openai-embeddings", `{"model":"m","input":"x","dimensions":1048577}`},
		{"voyage-embeddings", `{"model":"m","input":"x","output_dtype":"ubinary","output_dimension":9}`},
		{"gemini-batch-embeddings", `{"requests":[{"content":{"parts":[{"text":"x"}]}}],"outputDimensionality":2}`},
		{"tei-sparse-embeddings", `{"inputs":"x","normalize":false}`},
		{"bedrock-embeddings", `{"inputText":"a","embeddingTypes":[]}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"image","images":["data:image/png;base64,!!!!"]}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"image","images":["https://example.invalid/image"]}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"search_query","texts":["x"],"images":[]}`},
		{"cohere-embed-v2", `{"model":"m","input_type":"search_query","texts":["x"],"embedding_types":["float","float"]}`},
	} {
		d := codec(t, tc.id)
		_, err := d.Request(requestFor(t, d, tc.raw))
		checkFailure(t, err, "unsupported_parameter")
	}
}
