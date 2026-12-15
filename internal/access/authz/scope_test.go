package authz

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestOrganizationIDsReturnsSortedSlice(t *testing.T) {
	t.Parallel()
	principal := Principal{
		Organizations: map[string]string{
			"org-e": "member",
			"org-b": "manager",
			"org-d": "member",
			"org-a": "manager",
			"org-c": "member",
		},
	}
	want := []string{"org-a", "org-b", "org-c", "org-d", "org-e"}
	for range 20 {
		got := principal.OrganizationIDs()
		if !slices.Equal(got, want) {
			t.Fatalf("OrganizationIDs() = %v, want %v", got, want)
		}
	}
}

func TestScopeVisibility(t *testing.T) {
	t.Parallel()
	roles := map[string]string{"a": "manager", "b": "member"}
	local := Principal{Projects: roles, Organizations: roles}
	if !slices.Equal(local.ProjectIDs(), []string{"a", "b"}) {
		t.Fatal(local.ProjectIDs())
	}
	status := func(err error) int {
		if err == nil {
			return 200
		}
		return err.(*problem.Problem).Status
	}
	for _, tc := range []struct {
		id   string
		need Need
		want int
	}{
		{"a", View, 200},
		{"a", Change, 200},
		{"b", View, 200},
		{"b", Change, 403},
		{"c", View, 404},
		{"c", Change, 404},
	} {
		if status(local.Project(&tc.id, tc.need)) != tc.want || status(local.Organization(tc.id, tc.need)) != tc.want {
			t.Error(tc)
		}
	}
	if status(local.Project(nil, View)) != 404 || status(local.Project(nil, Change)) != 404 {
		t.Fatal("visible unassigned project")
	}
	for _, role := range []string{RoleOwner, RoleOperator} {
		p := Principal{AllProjects: true, User: User{Role: role}}
		if p.Project(nil, Change) != nil || p.Organization("c", View) != nil || (p.Organization("c", Change) == nil) != (role == RoleOwner) {
			t.Error(role)
		}
	}
	token := Principal{Kind: "machine", AllProjects: true}
	if token.Delegated([]Operation{Read}, RoleOwner).Organization("c", Change) == nil ||
		token.Delegated([]Operation{Access}, RoleOwner).Organization("c", Change) != nil {
		t.Fatal("organization change ignored delegated access")
	}
}

func TestProjectFilter(t *testing.T) {
	t.Parallel()
	const id = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	p := Principal{Projects: map[string]string{id: "member"}}
	for _, tc := range []struct {
		raw, want string
		status    int
	}{
		{"", "", 0},
		{"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", id, 0},
		{"bad", "", 422},
		{"00000000-0000-0000-0000-000000000000", "", 422},
		{"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb", "", 404},
	} {
		got, err := p.ProjectFilter(httptest.NewRequest("GET", "/?project_id="+tc.raw, nil))
		if got != tc.want || (err == nil) != (tc.status == 0) || err != nil && err.(*problem.Problem).Status != tc.status {
			t.Error(tc, got, err)
		}
	}
}
