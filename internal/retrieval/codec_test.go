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
