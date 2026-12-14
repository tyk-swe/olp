package openai

import (
	"encoding/json"
	"fmt"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func validateRerank(fields map[string]json.RawMessage) error {
	query, ok := stringField(fields, "query")
	if !ok || len(query) < 1 || len(query) > 100000 {
		return invalid("query", "query must be a string of 1 to 100,000 characters.")
	}
	raw, present := fields["documents"]
	items, ok := arrayField(fields, "documents")
	if !present || isNull(raw) || !ok || len(items) < 1 {
		return invalid("documents", "documents must be a non-empty array.")
	}
	for i, item := range items {
		var document string
		if err := json.Unmarshal(item, &document); err == nil && !isNull(item) {
			if len(document) > 1<<20 {
				return invalid(fmt.Sprintf("documents[%d]", i), "Each document must be at most 1 MiB.")
			}
			continue
		}
		if _, err := object(item); err != nil {
			return invalid(fmt.Sprintf("documents[%d]", i), "Each document must be a string or object.")
		}
	}
	if raw, present := fields["top_n"]; present && !isNull(raw) {
		n, ok := wire.ParseIntegralInt64(raw)
		if !ok || n < 1 {
			return invalid("top_n", "top_n must be a positive integer.")
		}
	}
	for _, name := range []string{"return_documents", "truncation"} {
		if raw, present := fields[name]; present && !isNull(raw) {
			var flag bool
			if err := json.Unmarshal(raw, &flag); err != nil {
				return invalid(name, name+" must be a boolean.")
			}
		}
	}
	return nil
}
