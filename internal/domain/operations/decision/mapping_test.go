package decision

import (
	"errors"
	"slices"
	"strings"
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

func checkFailure(t *testing.T, err error, code string) {
	t.Helper()
	var failure *oif.Incompatibility
	if !errors.As(err, &failure) || failure.Code != code {
		t.Errorf("expected %s got %#v", code, err)
	}
}

func TestDecisionMappingRejectsLossyInputs(t *testing.T) {
	t.Parallel()
	src := codec(t, OpenAI)
	for _, questions := range []string{
		`"questions":[{"type":"choice","instructions":"?","choices":[{"value":true},{"value":"true"}]}]`,
		`"questions":[{"type":"score","instructions":"?","levels":[{"label":"a","description":"detail"},{"label":"b"}]}]`,
		`"safety_identifier":"user","questions":[{"type":"predicate","instructions":"?"}]`,
	} {
		req := requestFor(t, src, `{"model":"route","input":"sample",`+questions+"}")
		view, err := src.Request(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = Mappings()[0].Lower(req, view)
		checkFailure(t, err, "unsupported_parameter")
	}
}

func TestGeminiMediaAndTextInspection(t *testing.T) {
	t.Parallel()
	d := codec(t, Gemini)
	makeRequest := func(input string) oif.Request {
		return requestFor(t, d, `{"model":"route","input":`+input+`,"questions":{"a/b~":{"type":"choice","instructions":"pick","criteria":{"yes":"accept","no":"reject"}}}}`)
	}
	req := makeRequest(`[{"type":"text","text":"a"},{"type":"text","text":"b"}]`)
	texts, err := d.InputText(req)
	if err != nil ||
		!slices.Contains(texts, operations.Text{Pointer: "/input", Value: "ab"}) || !slices.Contains(texts, operations.Text{Pointer: "/questions/a~1b~0/criteria/yes", Value: "accept"}) {
		t.Fatalf("texts %+v %v", texts, err)
	}
	for input, fetched := range map[string]bool{
		`{"type":"image","mime_type":"image/png","data":"YQ=="}`:                                false,
		`{"type":"document","mime_type":"application/pdf","uri":"https://example.invalid/doc"}`: true,
	} {
		media := makeRequest(input)
		if _, err := d.Request(media); err != nil || d.FetchedDocument(media) != fetched {
			t.Fatalf("%s fetch mismatch %v", input, err)
		}
		_, err := d.InputText(media)
		checkFailure(t, err, "policy_conflict")
	}
	for _, input := range []string{
		"[]",
		`{"type":"image","mime_type":"audio/wav","data":"x"}`,
		`{"type":"image","mime_type":"image/png","uri":"https://example.invalid","data":"x"}`,
		`{"type":"image","mime_type":"image/png","uri":"https://user@example.invalid"}`,
	} {
		_, err := d.Request(makeRequest(input))
		checkFailure(t, err, "unsupported_parameter")
	}
	const answer = `{"answers":{"a/b~":{"type":"choice","confidence":1,"choice":"yes","probabilities":{"yes":1,"no":0}}},"usage":{"total_input_tokens":3,"total_output_tokens":0,"total_tokens":3}}`
	for _, raw := range []string{answer, `{"prompt_feedback":{"block_reason":"blocked"}}`} {
		if _, err := d.Result(req, resultFor(t, req, raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{strings.Replace(answer, "a/b~", "other", 1), strings.Replace(answer, `"no"`, `"missing"`, 1), `{"prompt_feedback":{"block_reason":"blocked"},` + answer[1:]} {
		_, err := d.Result(req, resultFor(t, req, raw))
		checkFailure(t, err, "fidelity_protocol_violation")
	}
}

func TestDecisionQuestionAndAnswerIdentity(t *testing.T) {
	t.Parallel()
	d := codec(t, OpenAI)
	const question = `{"type":"predicate","name":"q","instructions":"ok?"}`
	const prefix = `{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"sample"}]}],"questions":[`
	for _, count := range []int{256, 257} {
		req := requestFor(t, d, prefix+strings.Repeat(question+",", count-1)+question+"]}")
		if _, err := d.Request(req); (err == nil) != (count == 256) {
			t.Errorf("%d questions %v", count, err)
		}
	}
	for _, q := range []string{
		"",
		`{"type":"choice","instructions":"?","choices":[{"value":"a"},{"value":"\u0061"}]}`,
		`{"type":"score","instructions":"?","levels":[{"label":"only"}]}`,
		`{"type":"noul","instructions":"?"}`,
	} {
		_, err := d.Request(requestFor(t, d, prefix+q+"]}"))
		checkFailure(t, err, "unsupported_parameter")
	}
	req := requestFor(t, d, prefix+question+"]}")
	texts, err := d.InputText(req)
	if err != nil || !slices.Contains(texts, operations.Text{Pointer: "/input/0/content/0/text", Value: "sample"}) {
		t.Fatalf("input %+v %v", texts, err)
	}
	const refusal = `{"model":"m","answers":[{"type":"refusal","name":"q"}],"usage":{"input_tokens":1,"output_tokens":0}}`
	if _, err := d.Result(req, resultFor(t, req, refusal)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(refusal, `"q"`, `"other"`, 1), strings.Replace(refusal, `"q"`, `"q","probability":1`, 1)} {
		_, err := d.Result(req, resultFor(t, req, bad))
		checkFailure(t, err, "fidelity_protocol_violation")
	}
}
