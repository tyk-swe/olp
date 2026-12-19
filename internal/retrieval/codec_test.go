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
