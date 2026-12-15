package ocr

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func targetCodec(t *testing.T, id string) (operations.Dialect, operations.Mapping) {
	t.Helper()
	registry, err := operations.NewRegistry(Definitions(), Mappings())
	if err != nil {
		t.Fatal(err)
	}
	d, ok := registry.Lookup(id, operations.Revision)
	mapping, found := registry.Mapping(identity(Mistral), d.Identity)
	if !ok || !found {
		t.Fatalf("missing target %s", id)
	}
	return d, mapping
}

func TestOCRPageMappingAndUnicodeProjection(t *testing.T) {
	t.Parallel()
	source := ocrRequest(t, `{"model":"route","document":{"type":"image_url","image_url":"data:image/png;base64,YQ=="},"pages":[0,3]}`)
	view, err := parseRequest(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id       string
		fields   map[string]string
		response string
	}{
		{Vertex, map[string]string{"/rawDocument/content": `"YQ=="`, "/rawDocument/mimeType": `"image/png"`, "/processOptions/individualPageSelector/pages": "[1,4]"},
			`{"document":{"text":"A𝄞雪","pages":[{"pageNumber":1,"layout":{"textAnchor":{"textSegments":[{"endIndex":"2"}]}}},{"pageNumber":4,"paragraphs":[{"layout":{"textAnchor":{"textSegments":[{"startIndex":2,"endIndex":3}]}}}]}]}}`},
		{AzureDocumentIntelligence, map[string]string{"/base64Source": `"YQ=="`, "/pages": `"1,4"`},
			`{"status":"succeeded","analyzeResult":{"modelId":"served","stringIndexType":"utf16CodeUnit","content":"A𝄞雪","pages":[{"pageNumber":1,"spans":[{"offset":0,"length":3}]},{"pageNumber":4,"spans":[{"offset":3,"length":1}]}]}}`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			t.Parallel()
			d, m := targetCodec(t, tc.id)
			doc, _, err := m.Lower(source, view)
			if err != nil {
				t.Fatal(err)
			}
			for path, want := range tc.fields {
				if got, ok := doc.Lookup(path); !ok || got.Raw() != want {
					t.Errorf("%s got %s want %s", path, got.Raw(), want)
				}
			}
			descriptor := oif.Descriptor{Dialect: d.Identity, Operation: d.Operation}
			target, err := oif.NewRequest(descriptor, doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Request(target); err != nil {
				t.Fatal(err)
			}
			result, err := oif.NewResult(descriptor, ocrResult(t, tc.response).Source(), oif.Complete)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := d.Result(target, result)
			if err != nil {
				t.Fatal(err)
			}
			projected, err := m.Project(source, result, parsed, "route")
			if err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string]string{
				"/model":                      `"route"`,
				"/pages/0/index":              "0",
				"/pages/0/markdown":           `"A𝄞"`,
				"/pages/1/index":              "3",
				"/pages/1/markdown":           `"雪"`,
				"/usage_info/pages_processed": "2",
			} {
				if got, ok := projected.Lookup(path); !ok || got.Raw() != want {
					t.Errorf("%s got %s want %s", path, got.Raw(), want)
				}
			}
		})
	}
}

func TestAzureWireSeparatesPageControlsAndPolls(t *testing.T) {
	t.Parallel()
	d, m := targetCodec(t, AzureDocumentIntelligence)
	source := ocrRequest(t, `{"model":"route","document":{"type":"document_url","document_url":"https://example.invalid/doc"},"pages":[4,0,2,1,2]}`)
	view, err := parseRequest(source)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := m.Lower(source, view)
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{Operation: d.Operation, Dialect: d.Identity}, doc)
	if err != nil {
		t.Fatal(err)
	}
	native, err := d.Request(req)
	if err != nil || !d.FetchedDocument(req) {
		t.Fatal("remote source", err)
	}
	poll, ok := d.Transport.(operations.PollTransport)
	if !ok {
		t.Fatal("missing polling contract")
	}
	wire, err := poll.Wire(native)
	if err != nil || wire.Query.Get("pages") != "1-3,5" || wire.Query.Get("stringIndexType") != "utf16CodeUnit" || string(wire.Body) != `{"urlSource":"https://example.invalid/doc"}` {
		t.Fatalf("wire %s %v %v", wire.Body, wire.Query, err)
	}
	for status, want := range map[string]operations.PollState{
		"running":    operations.PollPending,
		"notStarted": operations.PollPending,
		"failed":     operations.PollFailed,
		"succeeded":  operations.PollSucceeded,
	} {
		if got, err := poll.Poll(ocrResult(t, `{"status":"`+status+`"}`).Source()); err != nil || got != want {
			t.Errorf("%s got %s %v", status, got, err)
		}
	}
	if _, err := poll.Poll(ocrResult(t, `{"status":"unknown"}`).Source()); err == nil {
		t.Fatal("unknown poll status")
	}
	_, vertex := targetCodec(t, Vertex)
	if _, _, err := vertex.Lower(source, view); err == nil {
		t.Fatal("remote document mapped to inline data")
	}
}

func TestAzureRejectsAmbiguousPageBoundaries(t *testing.T) {
	t.Parallel()
	d, m := targetCodec(t, AzureDocumentIntelligence)
	req := ocrRequest(t, `{"model":"m","base64Source":"YQ=="}`).WithDescriptor(oif.Descriptor{Dialect: d.Identity, Operation: d.Operation})
	const raw = `{"status":"succeeded","analyzeResult":{"modelId":"m","content":"𝄞a","stringIndexType":"utf16CodeUnit","pages":[{"pageNumber":1,"spans":[{"offset":0,"length":2}]}]}}`
	for from, to := range map[string]string{
		`"length":2`:                        `"length":1`,
		"utf16CodeUnit":                     "byte",
		`"pageNumber":1`:                    `"pageNumber":0`,
		`"offset":0`:                        `"offset":9223372036854775807`,
		`"spans":[{"offset":0,"length":2}]`: `"spans":[]},{"pageNumber":2`,
	} {
		result := ocrResult(t, strings.Replace(raw, from, to, 1))
		parsed, err := d.Result(req, result)
		if err == nil {
			_, err = m.Project(req, result, parsed, "route")
		}
		var failure *oif.Incompatibility
		if !errors.As(err, &failure) || failure.Code != "fidelity_protocol_violation" {
			t.Errorf("replacement %s got %v", to, err)
		}
	}
}

func TestDocumentLocationAndInspectionBoundaries(t *testing.T) {
	t.Parallel()
	vertex, _ := targetCodec(t, Vertex)
	azure, _ := targetCodec(t, AzureDocumentIntelligence)
	for _, uri := range []string{"gs://bucket/doc", "gs://bucket/../doc", "gs://bucket/a//b", "gs://bucket/doc?x", "gs://bucket/"} {
		req := ocrRequest(t, `{"gcsDocument":{"gcsUri":"`+uri+`","mimeType":"application/pdf"}}`).WithDescriptor(oif.Descriptor{Dialect: vertex.Identity, Operation: vertex.Operation})
		_, err := vertex.Request(req)
		if uri == "gs://bucket/doc" {
			if got, ok := vertex.DocumentLocation(req); err != nil || !ok || got != uri {
				t.Errorf("location %q %v", got, err)
			}
		} else if err == nil {
			t.Errorf("accepted %s", uri)
		}
	}
	for _, raw := range []string{`"urlSource":"https://example.invalid"`, `"pages":"0"`, `"pages":"4-2"`, `"pages":"1,,2"`} {
		req := ocrRequest(t, `{"model":"m","base64Source":"YQ==",`+raw+"}").WithDescriptor(oif.Descriptor{Dialect: azure.Identity, Operation: azure.Operation})
		if _, err := azure.Request(req); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	if _, err := vertex.OutputText(ocrResult(t, `{"document":{"pages":[{"image":{"content":"YQ=="}}]}}`)); err == nil {
		t.Fatal("binary output treated as inspectable")
	}
	texts, err := azure.OutputText(ocrResult(t, `{"analyzeResult":{"modelId":"m","content":"read","contentFormat":"text"}}`))
	if err != nil || !slices.Equal(texts, []operations.Text{{Pointer: "/analyzeResult/content", Value: "read"}}) {
		t.Fatalf("inspection %+v %v", texts, err)
	}
}
