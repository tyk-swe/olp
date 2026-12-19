package tokenization

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func tokenRequest(t *testing.T, dialectID, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity,
		Dialect:   oif.Identity{ID: dialectID, Revision: operations.Revision},
	}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func tokenResult(t *testing.T, dialectID, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	res, err := oif.NewResult(oif.Descriptor{
		Operation: identity,
		Dialect:   oif.Identity{ID: dialectID, Revision: operations.Revision},
	}, doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tokenDialect(t *testing.T, id string) operations.Dialect {
	t.Helper()
	for _, d := range Definitions() {
		if d.Identity.ID == id {
			return d
		}
	}
	t.Fatalf("missing dialect %s", id)
	return operations.Dialect{}
}

func TestTEITokenizeEnforcesBatchScopeTokenIDsAndOffsets(t *testing.T) {
	t.Parallel()
	d := tokenDialect(t, "tei-tokenize")
	batchReq := tokenRequest(t, "tei-tokenize", `{"inputs":["hi","bye"],"add_special_tokens":true,"prompt_name":null}`)
	validRes := tokenResult(t, "tei-tokenize", `[[{"id":1,"text":"<s>","special":true,"start":null,"stop":null},{"id":42,"text":"hi","special":false,"start":0,"stop":2}],[{"id":99,"text":"bye","special":false,"start":0,"stop":3}]]`)
	if _, err := d.Result(batchReq, validRes); err != nil {
		t.Fatalf("tei-tokenize rejected valid batch result: %v", err)
	}

	invalidResults := map[string]string{
		"wrong batch length":        `[[{"id":1,"text":"hi","special":false,"start":0,"stop":2}]]`,
		"32-bit token id overflow":  `[[{"id":18446744073709551615,"text":"hi","special":false,"start":0,"stop":2}],[]]`,
		"stop before start":         `[[{"id":1,"text":"hi","special":false,"start":5,"stop":2}],[]]`,
		"half-null offset pair":     `[[{"id":1,"text":"hi","special":false,"start":0,"stop":null}],[]]`,
		"negative token id":         `[[{"id":-1,"text":"hi","special":false,"start":0,"stop":2}],[]]`,
		"missing special bool flag": `[[{"id":1,"text":"hi","start":0,"stop":2}],[]]`,
	}
	for name, body := range invalidResults {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := d.Result(batchReq, tokenResult(t, "tei-tokenize", body)); err == nil {
				t.Fatalf("tei-tokenize accepted invalid result: %s", name)
			}
		})
	}
}
