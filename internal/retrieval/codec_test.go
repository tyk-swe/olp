package retrieval

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

func TestVectorThresholdRequiresANumber(t *testing.T) {
	t.Parallel()
	const resource = "projects/project/locations/region/ragCorpora/docs"
	for _, threshold := range []string{"null", `"0.5"`} {
		if _, err := Encode(ids.RetrievalVertex, resource, Fields{}, []byte(`{"query":"hello","vector_distance_threshold":`+threshold+`}`)); err == nil {
			t.Errorf("accepted vector distance threshold %s", threshold)
		}
	}
}

func TestSearchFieldsRequirePaths(t *testing.T) {
	t.Parallel()
	fields := Fields{ID: "id", Text: "content", Search: []string{"title", ""}}
	if body, err := Encode(ids.RetrievalAzure, "docs", fields, []byte(`{"query":"hello"}`)); err == nil {
		t.Fatalf("sent an empty search path in %s", body)
	}
}

func TestEncodeRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	fields := Fields{Metadata: map[string]string{"category": "category"}}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"top-level", `{"query":"hello","extra":true}`},
		{"filter", `{"query":"hello","filters":{"type":"eq","key":"category","value":"ops","extra":1}}`},
		{"nested filter", `{"query":"hello","filters":{"type":"and","filters":[{"type":"eq","key":"category","value":"ops","extra":1}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if body, err := Encode(ids.RetrievalBedrock, "KB12345678", fields, []byte(tc.raw)); err == nil {
				t.Fatalf("accepted unknown field in %s -> %s", tc.raw, body)
			}
		})
	}
}

func TestBedrockFilterValueTypes(t *testing.T) {
	t.Parallel()
	fields := Fields{Metadata: map[string]string{
		"category": "category",
		"score":    "score",
		"active":   "active",
	}}
	for _, tc := range []struct {
		name    string
		filter  string
		wantErr bool
	}{
		// Equality operators accept string, number, and bool.
		{"eq string", `{"type":"eq","key":"category","value":"ops"}`, false},
		{"eq number", `{"type":"eq","key":"score","value":42}`, false},
		{"eq bool", `{"type":"eq","key":"active","value":true}`, false},
		{"ne string", `{"type":"ne","key":"category","value":"ops"}`, false},
		{"ne number", `{"type":"ne","key":"score","value":3.14}`, false},
		{"ne bool", `{"type":"ne","key":"active","value":false}`, false},

		// Ordering operators accept numbers only.
		{"gt int", `{"type":"gt","key":"score","value":10}`, false},
		{"gte float", `{"type":"gte","key":"score","value":0.5}`, false},
		{"lt negative", `{"type":"lt","key":"score","value":-1}`, false},
		{"lte zero", `{"type":"lte","key":"score","value":0}`, false},
		{"gt string rejected", `{"type":"gt","key":"category","value":"2025-01-01"}`, true},
		{"gte string rejected", `{"type":"gte","key":"score","value":"10"}`, true},
		{"lt string rejected", `{"type":"lt","key":"category","value":"z"}`, true},
		{"lte string rejected", `{"type":"lte","key":"category","value":"a"}`, true},
		{"gt bool rejected", `{"type":"gt","key":"active","value":true}`, true},

		// Membership operators accept strings and numbers, but reject booleans.
		{"in strings", `{"type":"in","key":"category","value":["ops","sec"]}`, false},
		{"in numbers", `{"type":"in","key":"score","value":[1,2.5]}`, false},
		{"nin strings", `{"type":"nin","key":"category","value":["draft"]}`, false},
		{"nin numbers", `{"type":"nin","key":"score","value":[0,1]}`, false},
		{"in bools rejected", `{"type":"in","key":"active","value":[true,false]}`, true},
		{"in mixed with bool rejected", `{"type":"in","key":"category","value":["ops",true]}`, true},
		{"nin bools rejected", `{"type":"nin","key":"active","value":[false]}`, true},
		{"nin mixed with bool rejected", `{"type":"nin","key":"score","value":[1,false]}`, true},

		// Nested compound filters (single-child and multi-child).
		{"nested and valid", `{"type":"and","filters":[{"type":"eq","key":"active","value":true},{"type":"gte","key":"score","value":5},{"type":"in","key":"category","value":["ops","sec"]}]}`, false},
		{"nested or valid", `{"type":"or","filters":[{"type":"lt","key":"score","value":10},{"type":"and","filters":[{"type":"ne","key":"active","value":false}]}]}`, false},
		{"nested single-child and invalid ordering", `{"type":"and","filters":[{"type":"gt","key":"category","value":"2025-01-01"}]}`, true},
		{"nested multi-child and invalid membership", `{"type":"and","filters":[{"type":"eq","key":"category","value":"ops"},{"type":"in","key":"active","value":[true]}]}`, true},
		{"nested or with invalid ordering child", `{"type":"or","filters":[{"type":"eq","key":"category","value":"ops"},{"type":"and","filters":[{"type":"lte","key":"score","value":"10"}]}]}`, true},
		{"nested or with invalid nin child", `{"type":"or","filters":[{"type":"eq","key":"score","value":1},{"type":"nin","key":"active","value":["ok",false]}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := `{"query":"hello","filters":` + tc.filter + `}`
			body, err := Encode(ids.RetrievalBedrock, "KB12345678", fields, []byte(raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got %s", tc.filter, body)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.filter, err)
			}
		})
	}
}

func TestAzureFilterPreservesStringOrderingAndBoolMembership(t *testing.T) {
	t.Parallel()
	fields := Fields{
		ID:   "id",
		Text: "content",
		Metadata: map[string]string{
			"category": "category",
			"active":   "active",
		},
	}
	for _, tc := range []struct {
		name   string
		filter string
	}{
		{"gt string", `{"type":"gt","key":"category","value":"2025-01-01"}`},
		{"gte string", `{"type":"gte","key":"category","value":"a"}`},
		{"lt string", `{"type":"lt","key":"category","value":"z"}`},
		{"lte string", `{"type":"lte","key":"category","value":"m"}`},
		{"in bools", `{"type":"in","key":"active","value":[true,false]}`},
		{"nin bools", `{"type":"nin","key":"active","value":[false]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := `{"query":"hello","filters":` + tc.filter + `}`
			if _, err := Encode(ids.RetrievalAzure, "docs", fields, []byte(raw)); err != nil {
				t.Fatalf("unexpected error for Azure filter %s: %v", tc.filter, err)
			}
		})
	}
}

func TestDecodeRequiresNonEmptyTextAndNumericScore(t *testing.T) {
	t.Parallel()
	azureFields := Fields{ID: "id", Text: "content"}
	for _, tc := range []struct {
		name          string
		backend       string
		fields        Fields
		raw           string
		wantErr       bool
		wantScore     string
		wantScoreKind string
	}{
		// Bedrock
		{"bedrock missing text", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{},"score":0.5}]}`, true, "", ""},
		{"bedrock empty text", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"  "},"score":0.5}]}`, true, "", ""},
		{"bedrock missing score", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"ok"}}]}`, true, "", ""},
		{"bedrock null score", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"ok"},"score":null}]}`, true, "", ""},
		{"bedrock string score", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"ok"},"score":"0.5"}]}`, true, "", ""},
		{"bedrock zero score", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"ok"},"score":0}]}`, false, "0", "score"},
		{"bedrock zero float score", ids.RetrievalBedrock, Fields{}, `{"retrievalResults":[{"content":{"text":"ok"},"score":0.0}]}`, false, "0.0", "score"},
		// Vertex
		{"vertex missing text", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"score":0.5}]}}`, true, "", ""},
		{"vertex empty text", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"","score":0.5}]}}`, true, "", ""},
		{"vertex missing score", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok"}]}}`, true, "", ""},
		{"vertex null score", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok","score":null,"distance":null}]}}`, true, "", ""},
		{"vertex string score", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok","score":"0.5"}]}}`, true, "", ""},
		{"vertex string distance", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok","distance":"0.5"}]}}`, true, "", ""},
		{"vertex zero score", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok","score":0}]}}`, false, "0", "score"},
		{"vertex zero distance", ids.RetrievalVertex, Fields{}, `{"contexts":{"contexts":[{"text":"ok","distance":0.0}]}}`, false, "0.0", "distance"},
		// Azure
		{"azure missing text", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","@search.score":0.5}]}`, true, "", ""},
		{"azure empty text", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":" \t\n ","@search.score":0.5}]}`, true, "", ""},
		{"azure missing score", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":"ok"}]}`, true, "", ""},
		{"azure null score", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":"ok","@search.score":null}]}`, true, "", ""},
		{"azure string score", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":"ok","@search.score":"0.5"}]}`, true, "", ""},
		{"azure zero score", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":"ok","@search.score":0}]}`, false, "0", "score"},
		{"azure zero float score", ids.RetrievalAzure, azureFields, `{"value":[{"id":"doc","content":"ok","@search.score":0.0}]}`, false, "0.0", "score"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			results, err := Decode(tc.backend, tc.fields, []byte(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got %+v", tc.raw, results)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(results) != 1 || results[0].Text != "ok" || results[0].Score.String() != tc.wantScore || results[0].ScoreKind != tc.wantScoreKind {
				t.Fatalf("unexpected results: %+v", results)
			}
		})
	}
}
