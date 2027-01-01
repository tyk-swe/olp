package ocr

import (
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func ocrRequest(t *testing.T, raw string) oif.Request {
	t.Helper()
	return dialectRequest(t, Mistral, raw)
}

func vertexRequest(t *testing.T, raw string) oif.Request {
	t.Helper()
	return dialectRequest(t, Vertex, raw)
}

func dialectRequest(t *testing.T, dialect, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity("ocr"),
		Dialect:   identity(dialect),
	}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func ocrResult(t *testing.T, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	res, err := oif.NewResult(oif.Descriptor{
		Operation: identity("ocr"),
		Dialect:   identity(Mistral),
	}, doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestParseRequestAcceptsAllowedFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{
			name: "all allowed fields with valid values",
			body: `{
				"model": "mistral-ocr-latest",
				"id": "req-123",
				"document": {"type": "document_url", "document_url": "https://example.com/doc.pdf", "document_name": "doc.pdf"},
				"pages": [0, 2],
				"image_limit": 5,
				"image_min_size": 100,
				"include_image_base64": true,
				"extract_header": false,
				"extract_footer": true,
				"table_format": "markdown"
			}`,
		},
		{
			name: "optional allowed fields set to null",
			body: `{
				"model": "mistral-ocr-latest",
				"id": null,
				"document": {"type": "image_url", "image_url": "https://example.com/img.png"},
				"pages": null,
				"image_limit": null,
				"image_min_size": null,
				"include_image_base64": null,
				"extract_header": null,
				"extract_footer": null,
				"table_format": null
			}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseRequest(ocrRequest(t, tc.body)); err != nil {
				t.Fatalf("parseRequest() unexpected error: %v", err)
			}
		})
	}
}

func TestParseRequestRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		field string
		value string
	}{
		{name: "bbox_annotation_format", field: "bbox_annotation_format", value: `{"type":"json_schema"}`},
		{name: "bbox_annotation_format null", field: "bbox_annotation_format", value: `null`},
		{name: "document_annotation_format", field: "document_annotation_format", value: `{"type":"json_schema"}`},
		{name: "document_annotation_format null", field: "document_annotation_format", value: `null`},
		{name: "document_annotation_prompt", field: "document_annotation_prompt", value: `"extract fields"`},
		{name: "document_annotation_prompt null", field: "document_annotation_prompt", value: `null`},
		{name: "include_blocks", field: "include_blocks", value: `true`},
		{name: "include_blocks null", field: "include_blocks", value: `null`},
		{name: "arbitrary unknown key", field: "custom_extra_param", value: `"value"`},
		{name: "arbitrary unknown key null", field: "custom_extra_param", value: `null`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := `{"model":"mistral-ocr-latest","document":{"type":"document_url","document_url":"https://example.com/doc.pdf"},"` + tc.field + `":` + tc.value + `}`
			_, err := parseRequest(ocrRequest(t, body))
			var failure *oif.Incompatibility
			if !errors.As(err, &failure) {
				t.Fatalf("parseRequest() error = %v, want *oif.Incompatibility", err)
			}
			if failure.Code != "unsupported_parameter" {
				t.Errorf("failure.Code = %q, want %q", failure.Code, "unsupported_parameter")
			}
			if failure.Field != tc.field {
				t.Errorf("failure.Field = %q, want %q", failure.Field, tc.field)
			}
		})
	}
}

func TestGCSURI(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		uri  string
		want bool
	}{
		{name: "valid bucket and object", uri: "gs://my-bucket/doc.pdf", want: true},
		{name: "valid nested path", uri: "gs://my-bucket/folder/sub/doc.pdf", want: true},
		{name: "http url", uri: "http://example.com/doc.pdf", want: false},
		{name: "https url", uri: "https://example.com/doc.pdf", want: false},
		{name: "uppercase http url", uri: "HTTP://example.com/doc.pdf", want: false},
		{name: "mixed-case https url", uri: "Https://example.com/doc.pdf", want: false},
		{name: "empty string", uri: "", want: false},
		{name: "scheme only", uri: "gs://", want: false},
		{name: "bucket without object", uri: "gs://my-bucket", want: false},
		{name: "bucket with trailing slash only", uri: "gs://my-bucket/", want: false},
		{name: "empty bucket", uri: "gs:///doc.pdf", want: false},
		{name: "parent traversal segment", uri: "gs://my-bucket/../secret.pdf", want: false},
		{name: "dot segment", uri: "gs://my-bucket/./doc.pdf", want: false},
		{name: "empty middle segment", uri: "gs://my-bucket/folder//doc.pdf", want: false},
		{name: "query string", uri: "gs://my-bucket/doc.pdf?alt=media", want: false},
		{name: "fragment", uri: "gs://my-bucket/doc.pdf#page=1", want: false},
		{name: "percent encoding", uri: "gs://my-bucket/doc%201.pdf", want: false},
		{name: "whitespace", uri: "gs://my-bucket/doc 1.pdf", want: false},
		{name: "backslash", uri: `gs://my-bucket/a\doc.pdf`, want: false},
		{name: "exceeds max length", uri: "gs://my-bucket/" + strings.Repeat("a", 1020), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := gcsURI(tc.uri); got != tc.want {
				t.Errorf("gcsURI(%q) = %v, want %v", tc.uri, got, tc.want)
			}
		})
	}
}

func TestParseVertexRequestGCSDocument(t *testing.T) {
	t.Parallel()
	t.Run("accepts valid gs uri", func(t *testing.T) {
		t.Parallel()
		body := `{"gcsDocument":{"gcsUri":"gs://my-bucket/folder/doc.pdf","mimeType":"application/pdf"}}`
		if _, err := parseVertexRequest(vertexRequest(t, body)); err != nil {
			t.Fatalf("parseVertexRequest() unexpected error: %v", err)
		}
	})

	rejected := []struct {
		name   string
		gcsURI string
	}{
		{name: "http url", gcsURI: `"http://example.com/doc.pdf"`},
		{name: "https url", gcsURI: `"https://example.com/doc.pdf"`},
		{name: "uppercase http url", gcsURI: `"HTTP://example.com/doc.pdf"`},
		{name: "mixed-case https url", gcsURI: `"Https://example.com/doc.pdf"`},
		{name: "empty string", gcsURI: `""`},
		{name: "bucket without object", gcsURI: `"gs://my-bucket"`},
		{name: "bucket with trailing slash", gcsURI: `"gs://my-bucket/"`},
		{name: "dot segment", gcsURI: `"gs://my-bucket/./doc.pdf"`},
		{name: "parent traversal", gcsURI: `"gs://my-bucket/../secret.pdf"`},
	}
	for _, tc := range rejected {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			body := `{"gcsDocument":{"gcsUri":` + tc.gcsURI + `,"mimeType":"application/pdf"}}`
			_, err := parseVertexRequest(vertexRequest(t, body))
			var failure *oif.Incompatibility
			if !errors.As(err, &failure) {
				t.Fatalf("parseVertexRequest() error = %v, want *oif.Incompatibility", err)
			}
			if failure.Code != "unsupported_parameter" {
				t.Errorf("failure.Code = %q, want %q", failure.Code, "unsupported_parameter")
			}
			if failure.Field != "gcsDocument.gcsUri" {
				t.Errorf("failure.Field = %q, want %q", failure.Field, "gcsDocument.gcsUri")
			}
		})
	}
}
