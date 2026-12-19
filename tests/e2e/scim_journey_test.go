//go:build e2e

package e2e_test

import (
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/scim"
	"github.com/tyk-swe/olp/tests/harness"
)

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
