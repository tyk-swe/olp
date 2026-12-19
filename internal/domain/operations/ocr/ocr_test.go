package ocr

import (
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
