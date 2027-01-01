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

func TestEmbeddingEncodingFormatValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		id           string
		raw          string
		wantEncoding string
		wantErr      bool
	}{
		{
			name:         "openai omitted",
			id:           "openai-embeddings",
			raw:          `{"model":"m","input":"x"}`,
			wantEncoding: "array",
		},
		{
			name:         "openai null",
			id:           "openai-embeddings",
			raw:          `{"model":"m","input":"x","encoding_format":null}`,
			wantEncoding: "array",
		},
		{
			name:         "openai float",
			id:           "openai-embeddings",
			raw:          `{"model":"m","input":"x","encoding_format":"float"}`,
			wantEncoding: "array",
		},
		{
			name:         "openai base64",
			id:           "openai-embeddings",
			raw:          `{"model":"m","input":"x","encoding_format":"base64"}`,
			wantEncoding: "base64",
		},
		{
			name:    "openai empty string",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":""}`,
			wantErr: true,
		},
		{
			name:    "openai int8",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":"int8"}`,
			wantErr: true,
		},
		{
			name:    "openai binary",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":"binary"}`,
			wantErr: true,
		},
		{
			name:    "openai number",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":123}`,
			wantErr: true,
		},
		{
			name:    "openai boolean",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":true}`,
			wantErr: true,
		},
		{
			name:    "openai array",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":[]}`,
			wantErr: true,
		},
		{
			name:    "openai object",
			id:      "openai-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":{}}`,
			wantErr: true,
		},
		{
			name:         "voyage omitted",
			id:           "voyage-embeddings",
			raw:          `{"model":"m","input":"x"}`,
			wantEncoding: "array",
		},
		{
			name:         "voyage null",
			id:           "voyage-embeddings",
			raw:          `{"model":"m","input":"x","encoding_format":null}`,
			wantEncoding: "array",
		},
		{
			name:         "voyage base64",
			id:           "voyage-embeddings",
			raw:          `{"model":"m","input":"x","encoding_format":"base64"}`,
			wantEncoding: "base64",
		},
		{
			name:    "voyage float rejected",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":"float"}`,
			wantErr: true,
		},
		{
			name:    "voyage empty string",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":""}`,
			wantErr: true,
		},
		{
			name:    "voyage int8",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":"int8"}`,
			wantErr: true,
		},
		{
			name:    "voyage number",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":123}`,
			wantErr: true,
		},
		{
			name:    "voyage boolean",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":true}`,
			wantErr: true,
		},
		{
			name:    "voyage array",
			id:      "voyage-embeddings",
			raw:     `{"model":"m","input":"x","encoding_format":[]}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := codec(t, tc.id)
			view, err := d.Request(requestFor(t, d, tc.raw))
			if tc.wantErr {
				var failure *oif.Incompatibility
				if !errors.As(err, &failure) || failure.Code != "unsupported_parameter" || failure.Field != "encoding_format" {
					t.Fatalf("expected unsupported_parameter on encoding_format, got %#v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected valid request, got %v", err)
			}
			req, ok := view.(Request)
			if !ok {
				t.Fatalf("expected embeddings.Request view, got %T", view)
			}
			if req.Format().Encoding != tc.wantEncoding {
				t.Fatalf("got format.Encoding=%q, want %q", req.Format().Encoding, tc.wantEncoding)
			}
		})
	}
}

func TestNativeEmbeddingOptionalNullFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		id         string
		raw        string
		wantErr    bool
		wantField  string
		wantFormat *Format
	}{
		{
			name: "cohere all optional fields null with texts",
			id:   "cohere-embed-v2",
			raw:  `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"embedding_types":null,"output_dimension":null,"max_tokens":null,"priority":null,"truncate":null,"images":null,"inputs":null}`,
			wantFormat: &Format{
				Layout:           "dense",
				DType:            "float",
				Encoding:         "array",
				BitsPerDimension: 32,
			},
		},
		{
			name: "cohere texts null with valid images",
			id:   "cohere-embed-v2",
			raw:  `{"model":"embed-v4","input_type":"image","texts":null,"images":["data:image/png;base64,YQ=="],"inputs":null}`,
		},
		{
			name:      "cohere texts null with invalid image URI still validates images",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"image","texts":null,"images":["not-a-data-uri"]}`,
			wantErr:   true,
			wantField: "images",
		},
		{
			name: "cohere texts and images null with valid inputs",
			id:   "cohere-embed-v2",
			raw:  `{"model":"embed-v4","input_type":"search_query","texts":null,"images":null,"inputs":[{"content":[{"type":"text","text":"hello"}]}]}`,
		},
		{
			name:      "cohere all input collections null rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":null,"images":null,"inputs":null}`,
			wantErr:   true,
			wantField: "texts",
		},
		{
			name:      "cohere multiple non-null input collections rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"images":["data:image/png;base64,YQ=="]}`,
			wantErr:   true,
			wantField: "images",
		},
		{
			name:      "cohere foreign alias null still rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"dimensions":null}`,
			wantErr:   true,
			wantField: "dimensions",
		},
		{
			name:      "cohere invalid non-null embedding_types rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"embedding_types":123}`,
			wantErr:   true,
			wantField: "embedding_types",
		},
		{
			name:      "cohere invalid non-null output_dimension rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"output_dimension":0}`,
			wantErr:   true,
			wantField: "output_dimension",
		},
		{
			name:      "cohere invalid non-null max_tokens rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"max_tokens":0}`,
			wantErr:   true,
			wantField: "max_tokens",
		},
		{
			name:      "cohere invalid non-null priority rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"priority":1000}`,
			wantErr:   true,
			wantField: "priority",
		},
		{
			name:      "cohere invalid non-null truncate rejected",
			id:        "cohere-embed-v2",
			raw:       `{"model":"embed-v4","input_type":"search_query","texts":["hello"],"truncate":"INVALID"}`,
			wantErr:   true,
			wantField: "truncate",
		},
		{
			name: "voyage null output_dtype and truncation preserve float32 default",
			id:   "voyage-embeddings",
			raw:  `{"model":"voyage-3","input":"hello","output_dtype":null,"truncation":null}`,
			wantFormat: &Format{
				Layout:           "dense",
				DType:            "float32",
				Encoding:         "array",
				BitsPerDimension: 32,
			},
		},
		{
			name:      "voyage invalid non-null output_dtype rejected",
			id:        "voyage-embeddings",
			raw:       `{"model":"voyage-3","input":"hello","output_dtype":"float16"}`,
			wantErr:   true,
			wantField: "output_dtype",
		},
		{
			name:      "voyage invalid non-null truncation rejected",
			id:        "voyage-embeddings",
			raw:       `{"model":"voyage-3","input":"hello","truncation":"true"}`,
			wantErr:   true,
			wantField: "truncation",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := codec(t, tc.id)
			view, err := d.Request(requestFor(t, d, tc.raw))
			if tc.wantErr {
				var failure *oif.Incompatibility
				if !errors.As(err, &failure) || failure.Code != "unsupported_parameter" || failure.Field != tc.wantField {
					t.Fatalf("expected unsupported_parameter on %q, got %#v", tc.wantField, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected valid request, got %v", err)
			}
			if tc.wantFormat != nil {
				req, ok := view.(Request)
				if !ok {
					t.Fatalf("expected embeddings.Request view, got %T", view)
				}
				if req.Format() != *tc.wantFormat {
					t.Fatalf("got format %+v, want %+v", req.Format(), *tc.wantFormat)
				}
			}
		})
	}
}

func TestCohereInputTextAllowsNullImages(t *testing.T) {
	t.Parallel()
	d := codec(t, "cohere-embed-v2")
	req := requestFor(t, d, `{"model":"embed-v4","input_type":"search_query","texts":["hello","world"],"images":null,"inputs":null}`)
	if _, err := d.Request(req); err != nil {
		t.Fatalf("expected valid request, got %v", err)
	}
	texts, err := d.InputText(req)
	if err != nil {
		t.Fatalf("expected cohereInputText to succeed with images:null, got %v", err)
	}
	want := []operations.Text{
		{Pointer: "/texts/0", Value: "hello"},
		{Pointer: "/texts/1", Value: "world"},
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("got texts %+v, want %+v", texts, want)
	}
}

func TestValidateEmbeddingMappingOutputDTypeNull(t *testing.T) {
	t.Parallel()
	d := codec(t, "voyage-embeddings")
	src := codec(t, "openai-embeddings")
	sourceReq := requestFor(t, src, `{"model":"m","input":"x"}`)

	if err := validateEmbeddingMapping(sourceReq, requestFor(t, d, `{"model":"m","input":"x","output_dtype":null,"input_type":null}`)); err != nil {
		t.Fatalf("expected null output_dtype to be accepted, got %v", err)
	}
	checkFailure(t, validateEmbeddingMapping(sourceReq, requestFor(t, d, `{"model":"m","input":"x","output_dtype":"int8"}`)), "target_capability")
}
