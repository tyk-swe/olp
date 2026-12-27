package routing

import (
	"fmt"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
)

func TestSelectPromptPublicationWeightedDistributionAndStickyAffinity(t *testing.T) {
	t.Parallel()
	projID := ids.New()
	pubID := ids.New()
	revA := ids.New()
	revB := ids.New()

	draft := agent.Draft{
		ProjectID: projID,
		Name:      "canary-prompt",
		Prompt: &prompts.Definition{
			Messages:       []prompts.Message{{Role: "user", Content: "Hi"}},
			VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{}, Required: []string{}},
		},
	}
	digest := agent.DraftDigest(draft)

	snap := &Snapshot{
		Generation: Generation{ID: ids.New()},
		AgentPublications: []agent.Revision{
			{
				ID:            revA,
				PublicationID: pubID,
				ProjectID:     projID,
				Kind:          "prompt",
				Digest:        digest,
				Definition:    draft,
				Labels:        []string{"production"},
				LabelWeights:  map[string]int{"production": 90},
			},
			{
				ID:            revB,
				PublicationID: pubID,
				ProjectID:     projID,
				Kind:          "prompt",
				Digest:        digest,
				Definition:    draft,
				Labels:        []string{"production"},
				LabelWeights:  map[string]int{"production": 10},
			},
		},
	}
	if err := snap.Compile(); err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	view := snap.ReadOnly()

	// 1. Sticky routing: repeated calls with the same affinity key always return the same revision.
	stickyKey := []byte("customer-tenant-42")
	first, ok := view.SelectPromptPublication(projID, pubID, "", "production", stickyKey)
	if !ok {
		t.Fatal("SelectPromptPublication returned not found")
	}
	for i := range 100 {
		got, ok := view.SelectPromptPublication(projID, pubID, "", "production", stickyKey)
		if !ok || got.ID != first.ID {
			t.Fatalf("iteration %d: sticky routing broke: got %q, want %q", i, got.ID, first.ID)
		}
	}

	// 2. Statistical distribution over 10,000 distinct affinity keys (90/10 split).
	const total = 10000
	counts := map[string]int{}
	for i := range total {
		got, ok := view.SelectPromptPublication(projID, pubID, "", "production", []byte(fmt.Sprintf("req-%d", i)))
		if !ok {
			t.Fatalf("request %d returned not found", i)
		}
		counts[got.ID]++
	}
	ratioA := float64(counts[revA]) / float64(total)
	ratioB := float64(counts[revB]) / float64(total)
	if ratioA < 0.87 || ratioA > 0.93 {
		t.Fatalf("revA ratio = %.4f, want ~0.90 (within [0.87, 0.93])", ratioA)
	}
	if ratioB < 0.07 || ratioB > 0.13 {
		t.Fatalf("revB ratio = %.4f, want ~0.10 (within [0.07, 0.13])", ratioB)
	}
}
