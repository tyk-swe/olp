package retained

import (
	"testing"

	"github.com/tyk-swe/olp/internal/resources"
)

func TestStandaloneAgentProjection(t *testing.T) {
	t.Parallel()
	rewrite, err := prepareRetainedAgent([]byte(`{"id":"native","base_agent":"","base_environment":{"env":{"KEY":"value"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := (surface{}).projectRetainedAgent(t.Context(), &resources.Resource{UpstreamID: "native", ID: "local"}, rewrite)
	if err != nil {
		t.Fatal(err)
	}
	root := retainedDoc(t, string(body)).Root()
	id, _ := root.Lookup("id")
	if text, _ := id.Text(); text != "local" {
		t.Fatalf("agent %s", body)
	}
	if _, present := root.Lookup("base_agent"); present {
		t.Fatalf("empty base %s", body)
	}
	for _, env := range []string{`"env-id"`, `{"env":{"KEY":{"credential":"ref"}}}`, `{"network":{"allowlist":[{"credential":"ref"}]}}`} {
		if _, err := prepareRetainedAgent([]byte(`{"id":"native","base_environment":` + env + `}`)); err == nil {
			t.Errorf("accepted %s", env)
		}
	}
}
