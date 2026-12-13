package retrieval

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/ids"
)

func TestEncodeAndDecodeTolerateRealWorldQueriesAndResults(t *testing.T) {
	t.Parallel()
	fields := Fields{Metadata: map[string]string{"env": "env_field"}}
	encoded, err := Encode(ids.RetrievalBedrock, "KB12345678", fields, []byte(`{"query":"hello","extra_hint":true,"filters":{"type":"and","filters":[{"type":"eq","key":"env","value":"prod"}]}}`))
	if err != nil {
		t.Fatalf("Encode 1-child compound filter + unknown field failed: %v", err)
	}
	var payload struct {
		RetrievalConfiguration struct {
			VectorSearchConfiguration struct {
				Filter map[string]any `json:"filter"`
			} `json:"vectorSearchConfiguration"`
		} `json:"retrievalConfiguration"`
	}
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	if _, hasEquals := payload.RetrievalConfiguration.VectorSearchConfiguration.Filter["equals"]; !hasEquals {
		t.Fatalf("1-child and filter was not unwrapped for Bedrock: %s", encoded)
	}

	results, err := Decode(ids.RetrievalBedrock, fields, []byte(`{"retrievalResults":[{"content":{"text":""},"location":{"type":"S3"}}]}`))
	if err != nil || len(results) != 1 || results[0].Text != "" || results[0].Score != "" {
		t.Fatalf("Decode omitted score / empty text: %+v %v", results, err)
	}
}
