package retrieval

import (
	"slices"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/retrieval"
)

func TestBindingPromotion(t *testing.T) {
	t.Parallel()

	b := Binding{
		Project:        " Main ",
		Name:           " Search ",
		Route:          "lookup",
		TargetProvider: "source",
		Backend:        ids.RetrievalBedrock,
		Resource:       "kb_1",
		KeyGrants:      []string{"z", "a", "z"},
		Enabled:        true,
	}
	entries, err := Render([]Binding{b})
	if err != nil {
		t.Fatal(err)
	}
	doc := contract.ConfigurationDocument{RetrievalBindings: entries}
	got, err := Parse(doc, promotion.NamesOf(doc))
	if err != nil || len(got.Bindings) != 1 {
		t.Fatalf("parse %v %v", got, err)
	}
	parsed := got.Bindings[0]
	if parsed.Project != "Main" || parsed.Name != "Search" || !parsed.Enabled || !slices.Equal(parsed.KeyGrants, []string{"a", "z"}) {
		t.Errorf("binding %+v", parsed)
	}
	target := contract.ConfigurationRouteTarget{Provider: "SOURCE", ProviderModel: "kb_1"}
	route := contract.ConfigurationRouteEntry{
		Slug:       "lookup",
		Project:    nullable.NewNullableWithValue("main"),
		Operations: []string{"retrieval"},
		Targets:    []contract.ConfigurationRouteTarget{target},
	}
	if !stagesTarget(route, parsed) {
		t.Fatal("matching target rejected")
	}
	route.Retired = new(true)
	if stagesTarget(route, parsed) {
		t.Fatal("retired route accepted")
	}
	route.Retired = nil
	route.Targets = append(route.Targets, target)
	if stagesTarget(route, parsed) {
		t.Fatal("ambiguous target accepted")
	}
	entry := (*entries)[0]
	duplicate, invalid, grant := entry, entry, entry
	duplicate.Name = "search"
	invalid.BackendResource = "a/b"
	grant.KeyGrants = []string{"bad\nkey"}
	for _, set := range [][]contract.ConfigurationRetrievalBinding{{entry, duplicate}, {invalid}, {grant}} {
		if _, err := Parse(contract.ConfigurationDocument{RetrievalBindings: &set}, promotion.Names{}); err == nil {
			t.Errorf("accepted %+v", set)
		}
	}
}

func TestBindingPlanDetectsGrantChanges(t *testing.T) {
	t.Parallel()

	in := retrieval.Input{ProjectID: "p", Name: "search", KeyGrants: []string{"reader"}, Enabled: true}
	stored := &retrieval.Binding{Input: in, RevisionID: "rev"}
	if storedAction(nil, in) != contract.ConfigurationPlanItemActionCreate ||
		storedAction(stored, in) != contract.ConfigurationPlanItemActionReuse {
		t.Fatal("missing or unchanged binding planned incorrectly")
	}
	restricted := in
	restricted.KeyGrants = []string{}
	if storedAction(stored, restricted) != contract.ConfigurationPlanItemActionReplace {
		t.Fatal("removing last key grant did not trigger replacement")
	}
}
