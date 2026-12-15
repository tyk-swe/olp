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

func resultFor(t *testing.T, req oif.Request, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSONString(raw, oif.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	result, err := oif.NewResult(req.Descriptor(), doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return result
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

func TestEmbeddingMappingPinsFloatStorageAndRestoresUsage(t *testing.T) {
	t.Parallel()
	mapping := Mappings()[0]
	src, dst := codec(t, mapping.Source.ID), codec(t, mapping.Target.ID)
	for _, extra := range []string{"", `,"encoding_format":"float"`} {
		req := requestFor(t, src, `{"model":"route","input":["sample"],"dimensions":2`+extra+"}")
		view, err := src.Request(req)
		if err != nil {
			t.Fatal(err)
		}
		lowered, _, err := mapping.Lower(req, view)
		if err != nil {
			t.Fatal(err)
		}
		checkFields(t, lowered, map[string]string{"/truncation": "false", "/encoding_format": "null", "/output_dimension": "2", "/input": `["sample"]`})
		if _, ok := lowered.Lookup("/dimensions"); ok {
			t.Fatal("source dimension control leaked")
		}
		target := requestFor(t, dst, lowered.Raw())
		if err := mapping.ValidateEffective(req, target); err != nil {
			t.Fatal(err)
		}
		for path, value := range map[string]string{"/output_dtype": `"int8"`, "/input_type": `"query"`} {
			changed, err := target.WithChanges(oif.Change{Pointer: path, Value: value, Origin: oif.ProviderDefault, Reason: "configured"})
			if err != nil {
				t.Fatal(err)
			}
			checkFailure(t, mapping.ValidateEffective(req, changed), "target_capability")
		}
		res := resultFor(t, target, `{"model":"served","data":[{"index":0,"embedding":[1.00,1e400]}],"usage":{"total_tokens":9}}`)
		parsed, err := dst.Result(target, res)
		if err != nil {
			t.Fatal(err)
		}
		projected, err := mapping.Project(req, res, parsed, "route")
		if err != nil {
			t.Fatal(err)
		}
		checkFields(t, projected, map[string]string{"/model": `"route"`, "/data/0/embedding": "[1.00,1e400]", "/usage/prompt_tokens": "9"})
		if _, err := src.Result(req, resultFor(t, req, projected.Raw())); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []string{`[1,2]`, `[[1]]`, `"text","extra":true`} {
		req := requestFor(t, src, `{"model":"route","input":`+input+"}")
		view, err := src.Request(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = mapping.Lower(req, view)
		checkFailure(t, err, "unsupported_parameter")
	}
}

func TestEmbeddingStorageAndInputCorrespondence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, request, valid string
		invalid                  []string
		raw                      bool
	}{
		{"indexed", "openai-embeddings",
			`{"model":"m","input":["a","b"]}`,
			`{"data":[{"index":1,"embedding":[1]},{"index":0,"embedding":[2]}]}`,
			[]string{`{"data":[]}`, `{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[2]}]}`, `{"data":[{"index":2,"embedding":[1]},{"index":0,"embedding":[2]}]}`}, false},
		{"float32 bytes", "openai-embeddings",
			`{"model":"m","input":"x","encoding_format":"base64","dimensions":1}`,
			`{"data":[{"index":0,"embedding":"AAAAAA=="}]}`,
			[]string{`{"data":[{"index":0,"embedding":"AAAA"}]}`, `{"data":[{"index":0,"embedding":"!!!!"}]}`}, false},
		{"packed", "voyage-embeddings",
			`{"model":"m","input":"a","output_dtype":"binary","output_dimension":16}`,
			`{"data":[{"index":0,"embedding":[-128,127]}]}`,
			[]string{`{"data":[{"index":0,"embedding":[1]}]}`, `{"data":[{"index":0,"embedding":[0,128]}]}`}, true},
		{"sparse", "tei-sparse-embeddings", `{"inputs":"a"}`, `[[{"index":0,"value":1e400}]]`, []string{`[[{"index":-1,"value":1}]]`}, true},
		{"multivector", "tei-multivector-embeddings", `{"inputs":"a"}`, `[[[1,2],[3,4]]]`, []string{`[[[1],[2,3]]]`, `[[[]]]`}, true},
		{"per item", "gemini-batch-embeddings",
			`{"requests":[{"content":{"parts":[{"text":"a"}]},"outputDimensionality":1},{"content":{"parts":[{"text":"b"}]},"outputDimensionality":2}]}`,
			`{"embeddings":[{"values":[1]},{"values":[1,2]}]}`,
			[]string{`{"embeddings":[{"values":[1,2]},{"values":[1]}]}`}, false},
		{"typed", "bedrock-embeddings",
			`{"inputText":"a","embeddingTypes":["binary","float"]}`,
			`{"embeddingsByType":{"binary":[0,1],"float":[1,2]}}`,
			[]string{`{"embeddingsByType":{"binary":[2,1],"float":[1,2]}}`, `{"embeddingsByType":{"float":[1,2]}}`}, true},
		{"multiple types", "cohere-embed-v2",
			`{"model":"m","input_type":"search_document","texts":["a"],"embedding_types":["float","int8"]}`,
			`{"embeddings":{"float":[[0.5]],"int8":[[-128]]}}`,
			[]string{`{"embeddings":{"float":[[0.5]],"int8":[[1,2]]}}`, `{"embeddings":{"float":[[0.5]]}}`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := codec(t, tc.id)
			req := requestFor(t, d, tc.request)
			view, err := d.Request(req)
			if err != nil {
				t.Fatal(err)
			}
			if client := d.RequiredClient(view); (client == operations.RawVectorClient) != tc.raw {
				t.Errorf("client %q", client)
			}
			if _, err := d.Result(req, resultFor(t, req, tc.valid)); err != nil {
				t.Fatal(err)
			}
			for _, bad := range tc.invalid {
				_, err := d.Result(req, resultFor(t, req, bad))
				checkFailure(t, err, "fidelity_protocol_violation")
			}
		})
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
