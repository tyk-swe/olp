package tokenization

import (
	"encoding/base64"
	"errors"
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

func TestCountDialectsValidateRequestsResultsAndResourceAffinity(t *testing.T) {
	t.Parallel()
	b64 := base64.StdEncoding.EncodeToString([]byte(`{"prompt":"hi"}`))
	valid := []struct {
		dialect string
		req     string
		res     string
	}{
		{"openai-input-tokens", `{"model":"gpt-5","input":"hello","truncation":"auto"}`, `{"object":"response.input_tokens","input_tokens":1e2}`},
		{"anthropic-count-tokens", `{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hello"}]}`, `{"input_tokens":12}`},
		{"gemini-count-tokens", `{"generateContentRequest":{"model":"models/gemini-2.5-pro","contents":[{"role":"user","parts":[{"text":"hi"}]}]}}`, `{"totalTokens":9,"cachedContentTokenCount":0,"promptTokensDetails":[{"modality":"TEXT","tokenCount":9}]}`},
		{"bedrock-count-tokens", `{"input":{"converse":{"messages":[{"role":"user","content":[{"text":"hi"}]}]}}}`, `{"inputTokens":7}`},
		{"bedrock-count-tokens", `{"input":{"invokeModel":{"body":"` + b64 + `"}}}`, `{"inputTokens":5}`},
	}
	for _, tc := range valid {
		d := tokenDialect(t, tc.dialect)
		req := tokenRequest(t, tc.dialect, tc.req)
		view, err := d.Request(req)
		if err != nil {
			t.Fatalf("%s rejected valid request: %v", tc.dialect, err)
		}
		if d.Estimate(view) < 1 {
			t.Fatalf("%s Estimate = %d, want >= 1", tc.dialect, d.Estimate(view))
		}
		if _, err := d.Result(req, tokenResult(t, tc.dialect, tc.res)); err != nil {
			t.Fatalf("%s rejected valid result: %v", tc.dialect, err)
		}
	}

	var incompatible *oif.Incompatibility
	resourceCases := []struct {
		name    string
		dialect string
		body    string
	}{
		{"openai previous_response_id", "openai-input-tokens", `{"input":"hi","previous_response_id":"resp_1"}`},
		{"openai item_reference", "openai-input-tokens", `{"input":[{"type":"item_reference","id":"item_1"}]}`},
		{"openai input_file file_id", "openai-input-tokens", `{"input":[{"type":"message","content":[{"type":"input_file","file_id":"file-1"}]}]}`},
		{"anthropic file source", "anthropic-count-tokens", `{"model":"c","messages":[{"role":"user","content":[{"type":"document","source":{"type":"file","file_id":"file_1"}}]}]}`},
		{"gemini cachedContent", "gemini-count-tokens", `{"generateContentRequest":{"cachedContent":"cachedContents/1"}}`},
		{"gemini fileData", "gemini-count-tokens", `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"files/1"}}]}]}`},
	}
	for _, tc := range resourceCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := tokenDialect(t, tc.dialect)
			_, err := d.Request(tokenRequest(t, tc.dialect, tc.body))
			var resourceProblem *oif.Incompatibility
			if !errors.As(err, &resourceProblem) || resourceProblem.Code != "resource_affinity" {
				t.Fatalf("%s error = %v, want resource_affinity", tc.name, err)
			}
		})
	}

	gemini := tokenDialect(t, "gemini-count-tokens")
	nested := tokenRequest(t, "gemini-count-tokens", `{"generateContentRequest":{"model":"models/gemini-route","contents":[{"role":"user","parts":[{"text":"hi"}]}]}}`)
	if err := gemini.ValidateRoute(nested, "gemini-route"); err != nil {
		t.Fatalf("ValidateRoute rejected matching route: %v", err)
	}
	if err := gemini.ValidateRoute(nested, "other-route"); !errors.As(err, &incompatible) || incompatible.Code != "resource_affinity" {
		t.Fatalf("ValidateRoute mismatched route error = %v, want resource_affinity", err)
	}
	changes, err := gemini.BindModel(nested.Document(), "models/gemini-2.5-flash")
	if err != nil || len(changes) != 1 || changes[0].Pointer != "/generateContentRequest/model" || changes[0].Value != `"models/gemini-2.5-flash"` {
		t.Fatalf("gemini BindModel = %+v, err=%v", changes, err)
	}

	openaiCount := tokenDialect(t, "openai-input-tokens")
	oaiReq := tokenRequest(t, "openai-input-tokens", `{"input":"hi"}`)
	if _, err := openaiCount.Result(oaiReq, tokenResult(t, "openai-input-tokens", `{"object":"wrong","input_tokens":3}`)); err == nil {
		t.Fatal("openai-input-tokens accepted wrong object discriminator")
	}
	if _, err := openaiCount.Result(oaiReq, tokenResult(t, "openai-input-tokens", `{"object":"response.input_tokens","input_tokens":1.5}`)); err == nil {
		t.Fatal("openai-input-tokens accepted fractional token count")
	}

	bedrock := tokenDialect(t, "bedrock-count-tokens")
	if _, err := bedrock.Request(tokenRequest(t, "bedrock-count-tokens", `{"input":{"invokeModel":{"body":"not-base64!"}}}`)); err == nil {
		t.Fatal("bedrock-count-tokens accepted invalid base64 invokeModel body")
	}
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

func TestTokenizationPolicyTextInspectsFunctionArgumentsAndFailsClosedOnOpaqueBodies(t *testing.T) {
	t.Parallel()
	var incompatible *oif.Incompatibility

	openaiCount := tokenDialect(t, "openai-input-tokens")
	fnCallReq := tokenRequest(t, "openai-input-tokens", `{"model":"gpt-5","input":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{\"url\":\"https://safe-in-schema.example\"}"}]}`)
	texts, err := openaiCount.InputText(fnCallReq)
	if err != nil {
		t.Fatalf("InputText rejected valid function_call arguments JSON: %v", err)
	}
	foundDecoded := false
	for _, entry := range texts {
		if entry.Value == "https://safe-in-schema.example" {
			foundDecoded = true
		}
	}
	if !foundDecoded {
		t.Fatalf("InputText did not decode function_call arguments: %+v", texts)
	}

	badArgsReq := tokenRequest(t, "openai-input-tokens", `{"input":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{not-json"}]}`)
	if _, err := openaiCount.InputText(badArgsReq); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("malformed function_call arguments error = %v, want policy_conflict", err)
	}

	bedrock := tokenDialect(t, "bedrock-count-tokens")
	b64 := base64.StdEncoding.EncodeToString([]byte(`{"prompt":"opaque"}`))
	invokeReq := tokenRequest(t, "bedrock-count-tokens", `{"input":{"invokeModel":{"body":"`+b64+`"}}}`)
	if _, err := bedrock.InputText(invokeReq); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("invokeModel InputText error = %v, want policy_conflict", err)
	}

	tokenize := tokenDialect(t, "tei-tokenize")
	if _, err := tokenize.InputText(tokenRequest(t, "tei-tokenize", `{"inputs":"hi","prompt_name":"passage"}`)); !errors.As(err, &incompatible) || incompatible.Code != "policy_conflict" {
		t.Fatalf("tei-tokenize non-null prompt_name error = %v, want policy_conflict", err)
	}
}
