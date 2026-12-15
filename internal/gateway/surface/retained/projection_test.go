package retained

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/retained"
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

func TestRetainedProviderPathsAndLocalPageCursors(t *testing.T) {
	t.Parallel()
	page := retainedPage{items: []json.RawMessage{[]byte(`{"id":"a"}`), []byte(`{"id":"b"}`)}, last: &resources.Resource{ID: "local", UpstreamID: "private"}, more: true}
	for _, tc := range []struct{ surface, op, pattern, id, path, key, want string }{
		{"openai", "container", "/v1/containers/{id}", "a/b", "containers/a%2Fb", "last_id", "b"},
		{"anthropic", "skill", "/anthropic/v1/skills/{id}", "a b", "skills/a%20b", "next_page", "local"},
		{"gemini", "context_cache", "/gemini/v1beta/cachedContents/{id}", "cachedContents/x", "cachedContents/x", "nextPageToken", "local"},
		{"native", "fine_tuning", "/native/vertex-tuning/jobs/{id}/cancel", "projects/p/tuningJobs/x", "tuningJobs/x:cancel", "nextPageToken", "local"},
	} {
		e := retained.Endpoint{Family: retained.Family{Surface: tc.surface, Operation: tc.op, Identity: "id", Collection: "data"}, Pattern: tc.pattern, Action: "cancel"}
		if got := retainedUpstreamPath(e, map[string]string{"id": tc.id}); got != tc.path {
			t.Errorf("path %q, want %q", got, tc.path)
		}
		doc := page.document(e)
		if doc[tc.key] != tc.want || tc.surface == "openai" && (doc["first_id"] != "a" || doc["has_more"] != true) {
			t.Errorf("page %v", doc)
		}
		if tc.op == "skill" {
			if v, ok := (retainedPage{}).document(e)["next_page"]; !ok || v != nil {
				t.Error("missing terminal page marker")
			}
		}
	}
}

func TestConversationItemCreateAndDeleteIdentity(t *testing.T) {
	t.Parallel()
	e := retained.Endpoint{Family: retained.Family{Kind: "conversation_item", Collection: "data", Identity: "id"}, Action: "create"}
	got, err := createIDs(e, []byte(`{"data":[{"id":"b"},{"id":"a"}]}`))
	if err != nil || !slices.Equal(got, []string{"b", "a"}) {
		t.Fatalf("ids %v %v", got, err)
	}
	for _, body := range []string{`{"id":"a"}`, `{"data":[{"id":"a"},{"id":"a"}]}`, `{"data":[{"id":"a"},{}]}`} {
		if _, err := createIDs(e, []byte(body)); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	deletion := retained.Endpoint{Family: e.Family, Action: "delete"}
	item, parent := &resources.Resource{UpstreamID: "item"}, &resources.Resource{UpstreamID: "parent"}
	for _, id := range []string{"item", "parent", "other"} {
		if deleteIdentityMatches(deletion, retainedDoc(t, `{"id":"`+id+`"}`), item, parent) != (id == "parent") {
			t.Errorf("wrong receipt decision for %s", id)
		}
	}
}
