package identity

import (
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/promotion"
)

func TestWorkloadIdentityPromotion(t *testing.T) {
	t.Parallel()

	id := ids.New()
	directory := promotion.DirectoryOf(map[string]string{id: "Main"})
	mapping := workload.Mapping{
		Name:          "reader",
		Match:         map[string]string{"/sub": "worker"},
		ProjectID:     id,
		Scopes:        []string{"models_read"},
		RouteGroups:   []string{"chat"},
		LimitTemplate: "standard",
	}
	source := workload.Config{
		Name:               "issuer",
		Issuer:             "https://identity.example.test",
		JWKSURL:            "https://identity.example.test/keys",
		Enabled:            true,
		MaxLifetimeSeconds: 600,
		Algorithms:         []string{"RS256"},
		Audiences:          []string{"gateway"},
		Mappings:           []workload.Mapping{mapping},
	}
	entry, err := entryOf(source, directory)
	if err != nil || entry.Mappings[0].Project != "Main" {
		t.Fatalf("export %+v %v", entry, err)
	}
	if _, err := entryOf(source, promotion.Directory{}); err == nil {
		t.Error("exported missing project")
	}
	parse := func(entries ...contract.ConfigurationWorkloadIssuer) (Desired, error) {
		return Parse(contract.ConfigurationDocument{WorkloadIssuers: nullable.NewNullableWithValue(entries)})
	}
	desired, err := parse(entry)
	if err != nil || !desired.NeedsPrepare() {
		t.Fatalf("parse %v", err)
	}
	if Authorize(Desired{}, authz.Principal{}) != nil || Authorize(desired, authz.Principal{}) == nil ||
		Authorize(desired, authz.Principal{User: authz.User{Role: authz.RoleOwner}, AllProjects: true}) != nil {
		t.Error("identity authorization ignored document contents or ownership")
	}
	fragment, err := Render(desired)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := configOf(fragment.WorkloadIssuers.GetOrEmpty()[0], func(name string) (string, error) {
		if name != "Main" {
			t.Fatalf("unexpected project %q", name)
		}
		return id, nil
	})
	if err != nil || !sameConfig(source, restored) {
		t.Fatalf("restored %+v %v", restored, err)
	}
	restored.DisabledKeyIDs = []string{}
	restored.Mappings[0].AllowedAgents = []string{}
	if !sameConfig(source, restored) {
		t.Error("empty lists caused replacement")
	}
	restored.Mappings[0].AllowProviderState = true
	if sameConfig(source, restored) {
		t.Error("missed change in provider state permission")
	}
	if _, err := parse(entry, entry); err == nil {
		t.Error("duplicate issuer accepted")
	}
	bad := entry
	bad.Mappings = []contract.ConfigurationWorkloadMapping{entry.Mappings[0]}
	bad.Mappings[0].AgentPrincipal = new(true)
	if _, err := parse(bad); err == nil {
		t.Error("agent mapping without client identity accepted")
	}
	bad.Mappings[0].Match = map[string]string{"/sub": "worker", "/client_id": "app"}
	if _, err := parse(bad); err != nil {
		t.Errorf("valid agent mapping: %v", err)
	}
}

func TestWorkloadCatalogResolution(t *testing.T) {
	t.Parallel()

	mapping := contract.ConfigurationWorkloadMapping{Project: "Main", LimitTemplate: "standard", RouteGroups: []string{"chat"}}
	directory := promotion.DirectoryOf(map[string]string{"p": "main"})
	available := map[string]catalog{"p": {templates: []string{"standard"}, groups: []string{"chat"}}}
	if detail, blocked := mappingProblem(true, mapping, directory, available, nil); blocked {
		t.Fatal(detail)
	}
	if _, blocked := mappingProblem(true, mapping, directory, available, map[string]contract.ConfigurationProjectEntry{"main": {Name: "Main"}}); !blocked {
		t.Error("removed route group inherited from destination")
	}
	if _, blocked := mappingProblem(false, mapping, directory, nil, nil); blocked {
		t.Error("disabled issuer requires active policy")
	}
	if _, blocked := mappingProblem(false, mapping, promotion.Directory{}, nil, nil); !blocked {
		t.Error("missing project accepted")
	}
}

func TestSCIMGrantNormalization(t *testing.T) {
	t.Parallel()

	g := group{Name: "team", Projects: []grant{{Project: "z", Role: "manager"}, {Project: "a", Role: "viewer"}}}
	groups, err := parseSCIM(nullable.NewNullableWithValue([]group{g}))
	if err != nil || groups[0].AccessScope != "assigned" {
		t.Fatalf("default scope %+v %v", groups, err)
	}
	rendered := renderSCIM(groups)
	if rendered[0].Projects[0].Project != "a" || !sameGroup(groups[0], rendered[0]) {
		t.Error("grant order caused change")
	}
	changed := group{
		Name:        "team",
		AccessScope: "assigned",
		Projects:    []grant{{Project: "a", Role: "manager"}, {Project: "z", Role: "manager"}},
	}
	if sameGroup(groups[0], changed) {
		t.Error("role change lost")
	}
	for _, bad := range [][]group{
		{g, {Name: " TEAM "}},
		{{Name: "team", Projects: []grant{{Project: "a", Role: "viewer"}, {Project: "A", Role: "manager"}}}},
	} {
		if _, err := parseSCIM(nullable.NewNullableWithValue(bad)); err == nil {
			t.Error("accepted duplicate group or grant")
		}
	}
}
