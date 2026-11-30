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

func TestModerationEnforcesInputScopesAndCategoryCorrespondence(t *testing.T) {
	t.Parallel()
	d := classDialect(t, "openai-moderation")

	single := classRequest(t, "moderation", "openai-moderation", `{"model":"omni-moderation-latest","input":"hello"}`)
	batch := classRequest(t, "moderation", "openai-moderation", `{"input":["first","second"]}`)
	multimodal := classRequest(t, "moderation", "openai-moderation", `{"input":[{"type":"text","text":"caption"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}`)
	for _, req := range []oif.Request{single, batch, multimodal} {
		view, err := d.Request(req)
		if err != nil {
			t.Fatalf("moderation Request rejected valid input: %v", err)
		}
		if d.Estimate(view) < 1 {
			t.Fatalf("moderation Estimate = %d, want >= 1", d.Estimate(view))
		}
	}

	changes, err := d.BindModel(single.Document(), "omni-moderation-2026")
	if err != nil || len(changes) != 1 || changes[0].Pointer != "/model" || changes[0].Value != `"omni-moderation-2026"` {
		t.Fatalf("BindModel = %+v, err=%v", changes, err)
	}

	oneResult := `{"id":"modr-1","model":"omni","results":[{"flagged":false,"categories":{"violence":false},"category_scores":{"violence":0.01},"category_applied_input_types":{"violence":["text"]}}]}`
	if _, err := d.Result(single, classResult(t, "moderation", "openai-moderation", oneResult)); err != nil {
		t.Fatalf("moderation single Result failed: %v", err)
	}
	if _, err := d.Result(multimodal, classResult(t, "moderation", "openai-moderation", oneResult)); err != nil {
		t.Fatalf("moderation joint-multimodal Result failed: %v", err)
	}
	if _, err := d.Result(batch, classResult(t, "moderation", "openai-moderation", oneResult)); err == nil {
		t.Fatal("moderation Result accepted 1 entry for a 2-item text batch")
	}

	invalidResults := map[string]string{
		"mismatched category score keys": `{"id":"m","model":"o","results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"violence":0.1}}]}`,
		"unknown applied category":       `{"id":"m","model":"o","results":[{"flagged":false,"categories":{"hate":false},"category_scores":{"hate":0.1},"category_applied_input_types":{"violence":["text"]}}]}`,
		"empty categories":               `{"id":"m","model":"o","results":[{"flagged":false,"categories":{},"category_scores":{}}]}`,
	}
	for name, body := range invalidResults {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := d.Result(single, classResult(t, "moderation", "openai-moderation", body)); err == nil {
				t.Fatalf("moderation Result accepted invalid payload: %s", name)
			}
		})
	}

	invalidRequests := map[string]string{
		"mixed string and object in batch": `{"input":["hello",{"type":"text","text":"world"}]}`,
		"unsupported multimodal block":     `{"input":[{"type":"audio","audio":"abc"}]}`,
		"empty image url":                  `{"input":[{"type":"image_url","image_url":{"url":""}}]}`,
	}
	for name, body := range invalidRequests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := d.Request(classRequest(t, "moderation", "openai-moderation", body)); err == nil {
				t.Fatalf("moderation Request accepted invalid payload: %s", name)
			}
		})
	}
}

func TestPredictAndScoringEnforceBatchCardinalityAndControls(t *testing.T) {
	t.Parallel()
	predict := classDialect(t, "tei-classification")
	singleSeq := classRequest(t, "classification", "tei-classification", `{"inputs":["premise","hypothesis"],"raw_scores":true,"truncate":true,"truncation_direction":"Right"}`)
	if _, err := predict.Result(singleSeq, classResult(t, "classification", "tei-classification", `[{"label":"entailment","score":0.92}]`)); err != nil {
		t.Fatalf("predict single sequence failed: %v", err)
	}
	batchSeq := classRequest(t, "classification", "tei-classification", `{"inputs":[["a"],["b","c"]]}`)
	if _, err := predict.Result(batchSeq, classResult(t, "classification", "tei-classification", `[[{"label":"pos","score":0.8}],[{"label":"neg","score":0.7}]]`)); err != nil {
		t.Fatalf("predict batch sequence failed: %v", err)
	}
	if _, err := predict.Result(batchSeq, classResult(t, "classification", "tei-classification", `[[{"label":"pos","score":0.8}]]`)); err == nil {
		t.Fatal("predict Result accepted wrong batch cardinality")
	}
	if _, err := predict.Request(classRequest(t, "classification", "tei-classification", `{"inputs":["a","b","c"]}`)); err == nil {
		t.Fatal("predict Request accepted 3-element sequence")
	}
	if _, err := predict.Request(classRequest(t, "classification", "tei-classification", `{"inputs":"a","truncation_direction":"Middle"}`)); err == nil {
		t.Fatal("predict Request accepted invalid truncation_direction")
	}

	scoring := classDialect(t, "tei-scoring")
	scoreReq := classRequest(t, "scoring", "tei-scoring", `{"inputs":{"source_sentence":"anchor","sentences":["s1","s2"]},"parameters":{"truncate":null,"truncation_direction":"left"}}`)
	if _, err := scoring.Result(scoreReq, classResult(t, "scoring", "tei-scoring", `[0.91,0.12]`)); err != nil {
		t.Fatalf("scoring Result failed: %v", err)
	}
	if _, err := scoring.Result(scoreReq, classResult(t, "scoring", "tei-scoring", `[0.91]`)); err == nil {
		t.Fatal("scoring Result accepted mismatched similarity score count")
	}
	if _, err := scoring.Request(classRequest(t, "scoring", "tei-scoring", `{"inputs":{"source_sentence":"anchor","sentences":[]}}`)); err == nil {
		t.Fatal("scoring Request accepted empty sentences")
	}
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
	if _, err := predict.InputText(extraField); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("extra field InputText error = %v, want policy_conflict", err)
	}

	outTexts, err := predict.OutputText(classResult(t, "classification", "tei-classification", `[{"label":"safe","score":0.99}]`))
	if err != nil || len(outTexts) != 3 {
		t.Fatalf("predict OutputText = %+v, err=%v", outTexts, err)
	}
}
