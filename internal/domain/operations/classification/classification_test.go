package classification

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func classRequest(t *testing.T, opID, dialectID, raw string) oif.Request {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	req, err := oif.NewRequest(oif.Descriptor{
		Operation: identity(opID),
		Dialect:   identity(dialectID),
	}, doc)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func classResult(t *testing.T, opID, dialectID, raw string) oif.Result {
	t.Helper()
	doc, err := oif.ParseJSON([]byte(raw), oif.Limits{MaxBytes: 64 << 10, MaxDepth: 32, MaxNodes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	res, err := oif.NewResult(oif.Descriptor{
		Operation: identity(opID),
		Dialect:   identity(dialectID),
	}, doc, oif.Complete)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func classDialect(t *testing.T, id string) operations.Dialect {
	t.Helper()
	for _, d := range Definitions() {
		if d.Identity.ID == id {
			return d
		}
	}
	t.Fatalf("missing dialect %s", id)
	return operations.Dialect{}
}

func TestPolicyTextExtractionFailsClosedOnUninspectedInputs(t *testing.T) {
	t.Parallel()
	moderation := classDialect(t, "openai-moderation")
	var incompatible *oif.Incompatibility

	imgReq := classRequest(t, "moderation", "openai-moderation", `{"input":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}`)
	if _, err := moderation.InputText(imgReq); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("image moderation InputText error = %v, want policy_conflict", err)
	}
	txtMulti := classRequest(t, "moderation", "openai-moderation", `{"input":[{"type":"text","text":"inspect me"}]}`)
	texts, err := moderation.InputText(txtMulti)
	if err != nil || len(texts) != 2 {
		t.Fatalf("text multimodal InputText = %+v, err=%v", texts, err)
	}

	scoring := classDialect(t, "tei-scoring")
	promptNamed := classRequest(t, "scoring", "tei-scoring", `{"inputs":{"source_sentence":"a","sentences":["b"]},"parameters":{"prompt_name":"query"}}`)
	if _, err := scoring.InputText(promptNamed); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("prompt_name InputText error = %v, want policy_conflict", err)
	}

	predict := classDialect(t, "tei-classification")
	extraField := classRequest(t, "classification", "tei-classification", `{"inputs":"hello","custom":"hidden"}`)
	if texts, err := predict.InputText(extraField); err != nil || len(texts) != 1 || texts[0].Value != "hello" {
		t.Fatalf("extra field InputText = %+v, err=%v", texts, err)
	}

	outTexts, err := predict.OutputText(classResult(t, "classification", "tei-classification", `[{"label":"safe","score":0.99}]`))
	if err != nil || len(outTexts) != 3 {
		t.Fatalf("predict OutputText = %+v, err=%v", outTexts, err)
	}
}
