//go:build e2e

package e2e_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/tests/harness"
)

func TestDirectoryProvisionsSearchesAndRemovesUsers(t *testing.T) {
	t.Parallel()
	s := startService(t)
	directory := s.installationToken(s.Owner(), "directory")
	provision := func(name string, emails ...any) string {
		return s.Want(directory, "POST", "/scim/v2/Users", map[string]any{
			"schemas": []string{"urn:ietf:params:scim:schemas:core:2.0:User"}, "userName": name + "@example.test", "displayName": name, "emails": emails,
		}, nil, http.StatusCreated)["id"].(string)
	}
	ada := provision("ada",
		map[string]any{"value": "ada@work.example.test", "type": "work", "primary": true},
		map[string]any{"value": "ada@home.example.test", "type": "home"})
	provision("grace")
	linus := provision("linus")
	search := func(parameters url.Values) (float64, []string) {
		page := s.Want(directory, "GET", "/scim/v2/Users?"+parameters.Encode(), nil, nil, http.StatusOK)
		names := []string{}
		for _, resource := range items(page["Resources"]) {
			names = append(names, text(resource, "userName"))
		}
		return page["totalResults"].(float64), names
	}

	if total, names := search(url.Values{"filter": {`userName eq "ADA@EXAMPLE.TEST"`}}); total != 1 || !slices.Equal(names, []string{"ada@example.test"}) {
		t.Errorf("a case-insensitive userName filter found %v of %v", names, total)
	}
	if total, names := search(url.Values{"sortBy": {"userName"}, "sortOrder": {"descending"}, "startIndex": {"2"}, "count": {"2"}}); total != 3 || !slices.Equal(names, []string{"grace@example.test", "ada@example.test"}) {
		t.Errorf("the page after the first user, sorted descending, held %v of %v", names, total)
	}

	patch := func(id string, operation map[string]any) map[string]any {
		return s.Want(directory, "PATCH", "/scim/v2/Users/"+id, map[string]any{
			"schemas": []string{"urn:ietf:params:scim:api:messages:2.0:PatchOp"}, "Operations": []any{operation},
		}, nil, http.StatusOK)
	}
	moved := patch(ada, map[string]any{"op": "replace", "path": `emails[type eq "home"].value`, "value": "ada@new.example.test"})
	addresses := map[string]string{}
	for _, email := range items(moved["emails"]) {
		addresses[text(email, "type")] = text(email, "value")
	}
	if addresses["home"] != "ada@new.example.test" || addresses["work"] != "ada@work.example.test" {
		t.Errorf("replacing the home address left %v", addresses)
	}
	patch(ada, map[string]any{"op": "replace", "path": "active", "value": false})
	if _, names := search(url.Values{"filter": {"active eq false"}}); !slices.Equal(names, []string{"ada@example.test"}) {
		t.Errorf("after deactivating one user, inactive users are %v", names)
	}

	s.Want(directory, "DELETE", "/scim/v2/Users/"+linus, nil, nil, http.StatusNoContent)
	s.Want(directory, "GET", "/scim/v2/Users/"+linus, nil, nil, http.StatusNotFound)
	if total, names := search(url.Values{}); total != 2 || slices.Contains(names, "linus@example.test") {
		t.Errorf("after removing a user the directory lists %v of %v", names, total)
	}
}

func TestDeletingAnEmptyProjectUpdatesSCIMGroups(t *testing.T) {
	t.Parallel()
	s := startService(t)
	owner := s.Owner()
	directory := s.installationToken(owner, "directory")
	project := s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "removable"}, harness.Idempotent(), http.StatusCreated)
	kept := s.Want(owner, "POST", "/api/v1/projects", map[string]string{"name": "keep"}, harness.Idempotent(), http.StatusCreated)
	assignments := func(group map[string]any) []map[string]any {
		t.Helper()
		extension, ok := group[scim.GroupExtension].(map[string]any)
		if !ok {
			t.Fatalf("group is missing its extension: %v", group)
		}
		return items(extension["projects"])
	}
	version := func(group map[string]any) string {
		t.Helper()
		metadata, ok := group["meta"].(map[string]any)
		if !ok {
			t.Fatalf("group is missing metadata: %v", group)
		}
		return text(metadata, "version")
	}
	before := s.Want(directory, "POST", "/scim/v2/Groups", map[string]any{
		"schemas":     []string{scim.GroupSchema, scim.GroupExtension},
		"displayName": "Directory group",
		scim.GroupExtension: map[string]any{"projects": []map[string]any{
			{"value": project["id"], "role": "viewer"}, {"value": kept["id"], "role": "manager"},
		}},
	}, nil, http.StatusCreated)
	if got := assignments(before); len(got) != 2 {
		t.Fatalf("initial group assignments = %v, want both projects", got)
	}

	s.Want(owner, "DELETE", "/api/v1/projects/"+text(project, "id"), nil, harness.Idempotent(harness.ETag(project)), http.StatusNoContent)
	path := "/scim/v2/Groups/" + text(before, "id")
	after := s.Want(directory, "GET", path, nil, nil, http.StatusOK)
	if got := assignments(after); len(got) != 1 || got[0]["value"] != kept["id"] || got[0]["role"] != "manager" {
		t.Fatalf("assignments after deletion = %v, want the surviving project", got)
	}
	if version(after) == version(before) {
		t.Fatal("deleting a project did not advance the affected group's version")
	}
	patched := s.Want(directory, "PATCH", path, map[string]any{
		"schemas":    []string{scim.PatchSchema},
		"Operations": []map[string]string{{"op": "replace", "path": "displayName", "value": "Renamed group"}},
	}, nil, http.StatusOK)
	if patched["displayName"] != "Renamed group" || len(assignments(patched)) != 1 {
		t.Errorf("renaming the group returned %v", patched)
	}
}
