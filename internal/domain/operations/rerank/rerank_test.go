package rerank

import (
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

func rerankRequest(t *testing.T, dialectID, raw string) oif.Request {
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

func rerankResult(t *testing.T, dialectID, raw string) oif.Result {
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

func TestLiftResultEnforcesCandidateIdentityEchoAndUsage(t *testing.T) {
	t.Parallel()
	req := rerankRequest(t, "rerank", `{"model":"rank-1","query":"cats","documents":["first","second"],"top_n":2,"return_documents":true}`)
	okRes := rerankResult(t, "rerank", `{"results":[{"index":1,"relevance_score":0.9,"document":{"text":"second"}},{"index":0,"relevance_score":0.4,"document":"first"}],"usage":{"total_tokens":42}}`)
	lifted, err := liftResult(req, okRes, "rerank")
	if err != nil {
		t.Fatalf("liftResult rejected valid result: %v", err)
	}
	if lifted.usage == nil || lifted.usage.TotalTokens == nil || *lifted.usage.TotalTokens != 42 {
		t.Fatalf("usage = %+v, want TotalTokens=42", lifted.usage)
	}

	cohereReq := rerankRequest(t, "cohere-rerank-v2", `{"model":"rank-1","query":"cats","documents":["first"]}`)
	cohereRes := rerankResult(t, "cohere-rerank-v2", `{"results":[{"index":0,"relevance_score":0.8}],"meta":{"billed_units":{"search_units":1}}}`)
	cohereLifted, err := liftResult(cohereReq, cohereRes, "cohere-rerank-v2")
	if err != nil {
		t.Fatalf("cohere liftResult returned error: %v", err)
	}
	if cohereLifted.usage == nil || cohereLifted.usage.MediaUnits == nil || *cohereLifted.usage.MediaUnits != "1" {
		t.Fatalf("cohere usage = %+v, want MediaUnits=1", cohereLifted.usage)
	}

	violations := map[string]struct {
		dialect string
		req     string
		res     string
	}{
		"empty candidates": {
			"rerank",
			`{"model":"m","query":"q","documents":["a","b"],"top_n":2}`,
			`{"results":[]}`,
		},
		"too many candidates": {
			"rerank",
			`{"model":"m","query":"q","documents":["a","b"],"top_n":1}`,
			`{"results":[{"index":0,"relevance_score":0.9},{"index":1,"relevance_score":0.5}]}`,
		},
		"duplicate document index": {
			"rerank",
			`{"model":"m","query":"q","documents":["a","b"]}`,
			`{"results":[{"index":0,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`,
		},
		"out-of-range index": {
			"voyage-rerank",
			`{"model":"m","query":"q","documents":["a"]}`,
			`{"data":[{"index":2,"relevance_score":0.9}]}`,
		},
		"missing echoed document when return_documents is true": {
			"rerank",
			`{"model":"m","query":"q","documents":["a"],"return_documents":true}`,
			`{"results":[{"index":0,"relevance_score":0.9}]}`,
		},
		"null echoed document when return_documents is true": {
			"rerank",
			`{"model":"m","query":"q","documents":["a"],"return_documents":true}`,
			`{"results":[{"index":0,"relevance_score":0.9,"document":null}]}`,
		},
		"negative total_tokens": {
			"rerank",
			`{"model":"m","query":"q","documents":["a"]}`,
			`{"results":[{"index":0,"relevance_score":0.9}],"usage":{"total_tokens":-5}}`,
		},
		"negative search_units": {
			"cohere-rerank-v2",
			`{"model":"m","query":"q","documents":["a"]}`,
			`{"results":[{"index":0,"relevance_score":0.9}],"meta":{"billed_units":{"search_units":-1}}}`,
		},
	}

	for name, tc := range violations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := liftResult(rerankRequest(t, tc.dialect, tc.req), rerankResult(t, tc.dialect, tc.res), tc.dialect); err == nil {
				t.Fatalf("liftResult accepted invalid result: %s", name)
			}
		})
	}

	// Truncated/normalized echoed document and omitted usage total_tokens are tolerated.
	if _, err := liftResult(
		rerankRequest(t, "tei-rerank", `{"query":"q","texts":["original text"],"return_text":true}`),
		rerankResult(t, "tei-rerank", `[{"index":0,"score":2.4,"text":"original"}]`),
		"tei-rerank",
	); err != nil {
		t.Fatalf("liftResult rejected truncated echoed document / raw logit score: %v", err)
	}
	if lifted, err := liftResult(
		rerankRequest(t, "rerank", `{"model":"m","query":"q","documents":["a","b"],"top_n":2}`),
		rerankResult(t, "rerank", `{"results":[{"index":0,"relevance_score":-1.2}],"usage":{}}`),
		"rerank",
	); err != nil || lifted.usage != nil {
		t.Fatalf("liftResult partial usage / filtered candidates: %+v %v", lifted, err)
	}
}

func TestLiftRequestOptionalNullControls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name                string
		dialect             string
		raw                 string
		wantErr             bool
		wantField           string
		wantReturnDocuments bool
	}{
		{
			name:    "cohere-rerank-v2 null max_tokens_per_doc priority and top_n",
			dialect: "cohere-rerank-v2",
			raw:     `{"model":"rerank-v3.5","query":"cats","documents":["a","b"],"top_n":null,"max_tokens_per_doc":null,"priority":null}`,
		},
		{
			name:    "rerank null return_documents leaves returnDocuments false",
			dialect: "rerank",
			raw:     `{"model":"rank-1","query":"cats","documents":["a"],"top_n":null,"return_documents":null}`,
		},
		{
			name:    "voyage-rerank null return_documents top_k and truncation",
			dialect: "voyage-rerank",
			raw:     `{"model":"rerank-2","query":"cats","documents":["a"],"top_k":null,"return_documents":null,"truncation":null}`,
		},
		{
			name:    "tei-rerank null return_text raw_scores and truncate",
			dialect: "tei-rerank",
			raw:     `{"query":"cats","texts":["a"],"return_text":null,"raw_scores":null,"truncate":null}`,
		},
		{
			name:                "rerank true return_documents sets returnDocuments true",
			dialect:             "rerank",
			raw:                 `{"model":"rank-1","query":"cats","documents":["a"],"return_documents":true}`,
			wantReturnDocuments: true,
		},
		{
			name:      "cohere-rerank-v2 foreign alias return_documents null rejected",
			dialect:   "cohere-rerank-v2",
			raw:       `{"model":"rerank-v3.5","query":"cats","documents":["a"],"return_documents":null}`,
			wantErr:   true,
			wantField: "return_documents",
		},
		{
			name:      "voyage-rerank foreign alias top_n null rejected",
			dialect:   "voyage-rerank",
			raw:       `{"model":"rerank-2","query":"cats","documents":["a"],"top_n":null}`,
			wantErr:   true,
			wantField: "top_n",
		},
		{
			name:      "rerank foreign alias top_k null rejected",
			dialect:   "rerank",
			raw:       `{"model":"rank-1","query":"cats","documents":["a"],"top_k":null}`,
			wantErr:   true,
			wantField: "top_k",
		},
		{
			name:      "tei-rerank foreign alias return_documents null rejected",
			dialect:   "tei-rerank",
			raw:       `{"query":"cats","texts":["a"],"return_documents":null}`,
			wantErr:   true,
			wantField: "return_documents",
		},
		{
			name:      "cohere-rerank-v2 invalid non-null max_tokens_per_doc zero rejected",
			dialect:   "cohere-rerank-v2",
			raw:       `{"model":"rerank-v3.5","query":"cats","documents":["a"],"max_tokens_per_doc":0}`,
			wantErr:   true,
			wantField: "max_tokens_per_doc",
		},
		{
			name:      "cohere-rerank-v2 invalid non-null max_tokens_per_doc string rejected",
			dialect:   "cohere-rerank-v2",
			raw:       `{"model":"rerank-v3.5","query":"cats","documents":["a"],"max_tokens_per_doc":"10"}`,
			wantErr:   true,
			wantField: "max_tokens_per_doc",
		},
		{
			name:      "cohere-rerank-v2 invalid non-null priority out of range rejected",
			dialect:   "cohere-rerank-v2",
			raw:       `{"model":"rerank-v3.5","query":"cats","documents":["a"],"priority":1000}`,
			wantErr:   true,
			wantField: "priority",
		},
		{
			name:      "rerank invalid non-null return_documents string rejected",
			dialect:   "rerank",
			raw:       `{"model":"rank-1","query":"cats","documents":["a"],"return_documents":"true"}`,
			wantErr:   true,
			wantField: "return_documents",
		},
		{
			name:      "voyage-rerank invalid non-null return_documents number rejected",
			dialect:   "voyage-rerank",
			raw:       `{"model":"rerank-2","query":"cats","documents":["a"],"return_documents":1}`,
			wantErr:   true,
			wantField: "return_documents",
		},
		{
			name:      "tei-rerank invalid non-null return_text string rejected",
			dialect:   "tei-rerank",
			raw:       `{"query":"cats","texts":["a"],"return_text":"false"}`,
			wantErr:   true,
			wantField: "return_text",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lifted, err := liftRequest(rerankRequest(t, tc.dialect, tc.raw), tc.dialect)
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
			if lifted.returnDocuments != tc.wantReturnDocuments {
				t.Fatalf("got returnDocuments=%v, want %v", lifted.returnDocuments, tc.wantReturnDocuments)
			}
		})
	}
}
