package project

import (
	"slices"
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestProjectGroupOwnership(t *testing.T) {
	t.Parallel()

	entries, err := Render([]Project{{Name: " Z ", RouteGroups: authority.RouteGroups{"routes": {"two", "one"}}}, {Name: "alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	doc := contract.ConfigurationDocument{
		Projects: entries,
		Routes:   []contract.ConfigurationRouteEntry{{Slug: "one", Project: nullable.NewNullableWithValue("z")}},
	}
	got, err := Parse(doc)
	if err != nil || len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "Z" ||
		!slices.Equal(got[1].RouteGroups["routes"], []string{"one", "two"}) {
		t.Fatalf("%+v %v", got, err)
	}
	doc.Routes[0].Project = nullable.NewNullableWithValue("alpha")
	if _, err := Parse(doc); err == nil {
		t.Fatal("group includes foreign route")
	}
	doc.Routes = nil
	doc.Projects = append(entries, contract.ConfigurationProjectEntry{Name: " z "})
	if _, err := Parse(doc); err == nil {
		t.Fatal("duplicate folded project")
	}
}

func TestProjectPlanSeparatesPublication(t *testing.T) {
	t.Parallel()

	state := State{byName: map[string]Current{"main": {ID: "p", Name: "main", Organization: new("org")}}}
	same := Project{Name: "Main", Organization: new("ORG")}
	if action(same, state) != contract.ConfigurationPlanItemActionReuse || checkMoves([]Project{same}, state) != nil ||
		action(Project{Name: "new"}, state) != contract.ConfigurationPlanItemActionCreate {
		t.Fatal("incorrect plan for existing or new project")
	}
	moved := Project{Name: "main", Organization: new("other")}
	if checkMoves([]Project{moved}, state) == nil {
		t.Fatal("allowed organization move")
	}
	changed := Project{Name: "main", Budget: &authority.BudgetPolicy{DailyCostLimit: new("5")}}
	if action(changed, state) != contract.ConfigurationPlanItemActionReplace {
		t.Error("ignored policy change")
	}
	published := []Project{{Name: "main", PublicCatalog: true}}
	p := authz.Principal{User: authz.User{Role: authz.RoleDeveloper}}
	if authorizeCatalog(p, []Project{same}, state) != nil || authorizeCatalog(p, published, state) == nil ||
		len(catalogItems(published, state)) != 1 {
		t.Error("catalog permissions did not follow publication change")
	}
}
