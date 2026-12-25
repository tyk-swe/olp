package ocr

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func ocrRequest(t *testing.T, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity("ocr"),
		Dialect:   identity(Mistral),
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
