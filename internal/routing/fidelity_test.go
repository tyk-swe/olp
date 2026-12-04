package routing

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/tyk-swe/olp/tests/fixtures"
)

func fidelitySnapshot(t *testing.T) Snapshot {
	t.Helper()
	raw, err := fixtures.Files.ReadFile("routing/attempt-order.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Snapshot Snapshot `json:"snapshot"`
	}
	if err = json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	return corpus.Snapshot
}

func TestSnapshotCompileRequiresExplicitProfiles(t *testing.T) {
	snapshot := fidelitySnapshot(t)
	slugs := slices.Sorted(maps.Keys(snapshot.Routes))
	if len(slugs) == 0 {
		t.Fatal("routing fixture has no routes")
	}
	if err := snapshot.Clone().Compile(); err != nil {
		t.Fatalf("profiled snapshot refused: %v", err)
	}
	for _, slug := range slugs {
		candidate := snapshot.Clone()
		for id, provider := range candidate.Providers {
			provider.ProfileID = ""
			provider.ProfileRevision = ""
			candidate.Providers[id] = provider
		}
		route := candidate.Routes[slug]
		route.Fidelity = RouteFidelity{Mode: FidelityStrict}
		candidate.Routes[slug] = route
		if err := candidate.Compile(); err == nil {
			t.Fatalf("snapshot for route %q compiled without explicit profiles", slug)
		}
	}
}
