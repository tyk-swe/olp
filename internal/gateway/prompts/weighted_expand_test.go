package prompts

import (
	"fmt"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestExpandWeightedPromptLabelTelemetryAndAffinity(t *testing.T) {
	t.Parallel()
	projID := ids.New()
	pubID := ids.New()
	revA := ids.New()
	revB := ids.New()

	draftA := agent.Draft{
		ProjectID: projID,
		Name:      "welcome",
		Prompt: &prompts.Definition{
			Messages:       []prompts.Message{{Role: "user", Content: "Variant A: {{name}}"}},
			VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}},
		},
	}
	draftB := agent.Draft{
		ProjectID: projID,
		Name:      "welcome",
		Prompt: &prompts.Definition{
			Messages:       []prompts.Message{{Role: "user", Content: "Variant B: {{name}}"}},
			VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}},
		},
	}

	snap := &routing.Snapshot{
		Generation: routing.Generation{ID: ids.New()},
		Routes: map[string]routing.Route{
			"gpt-route": {
				ID:        ids.New(),
				Slug:      "gpt-route",
				ProjectID: &projID,
				Fidelity:  routing.RouteFidelity{Mode: routing.FidelityTransformed},
			},
		},
		AgentPublications: []agent.Revision{
			{
				ID: revA, PublicationID: pubID, ProjectID: projID, Kind: "prompt",
				Digest: agent.DraftDigest(draftA), Definition: draftA,
				Labels: []string{"production"}, LabelWeights: map[string]int{"production": 50},
			},
			{
				ID: revB, PublicationID: pubID, ProjectID: projID, Kind: "prompt",
				Digest: agent.DraftDigest(draftB), Definition: draftB,
				Labels: []string{"production"}, LabelWeights: map[string]int{"production": 50},
			},
		},
	}
	view := snap.ReadOnly()

	admit := func(*routing.Route) *fault.Error { return nil }

	// Sticky routing with affinity_key in olp_prompt
	bodySticky := fmt.Sprintf(`{"model":"gpt-route","olp_prompt":{"id":%q,"label":"production","affinity_key":"user-123","variables":{"name":"Ada"}}}`, pubID)
	docSticky, err := protocols.ParseSource(wire.Chat, []byte(bodySticky))
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	_, firstRef, fErr := Expand(Scope{Snapshot: view, MaxBodyBytes: 1 << 20, Admit: admit, RequestID: "req-1"}, wire.Chat, docSticky, "")
	if fErr != nil {
		t.Fatalf("Expand failed: %v", fErr)
	}
	if firstRef == nil || firstRef.ID != pubID || firstRef.Label != "production" || (firstRef.RevisionID != revA && firstRef.RevisionID != revB) {
		t.Fatalf("unexpected PromptReference: %+v", firstRef)
	}
	for i := range 20 {
		_, ref, fErr := Expand(Scope{Snapshot: view, MaxBodyBytes: 1 << 20, Admit: admit, RequestID: fmt.Sprintf("req-%d", i)}, wire.Chat, docSticky, "")
		if fErr != nil {
			t.Fatalf("Expand iteration %d failed: %v", i, fErr)
		}
		if ref.RevisionID != firstRef.RevisionID || ref.Label != "production" {
			t.Fatalf("sticky affinity_key changed revision: got %+v, want %+v", ref, firstRef)
		}
	}

	// Distribution without affinity_key uses RequestID
	bodyUnpinned := fmt.Sprintf(`{"model":"gpt-route","olp_prompt":{"id":%q,"label":"production","variables":{"name":"Ada"}}}`, pubID)
	docUnpinned, err := protocols.ParseSource(wire.Chat, []byte(bodyUnpinned))
	if err != nil {
		t.Fatalf("ParseSource failed: %v", err)
	}
	seen := map[string]int{}
	for i := range 200 {
		_, ref, fErr := Expand(Scope{Snapshot: view, MaxBodyBytes: 1 << 20, Admit: admit, RequestID: fmt.Sprintf("unpinned-%d", i)}, wire.Chat, docUnpinned, "")
		if fErr != nil {
			t.Fatalf("Expand failed: %v", fErr)
		}
		if ref.Label != "production" {
			t.Fatalf("expected label=production, got %q", ref.Label)
		}
		seen[ref.RevisionID]++
	}
	if seen[revA] == 0 || seen[revB] == 0 {
		t.Fatalf("expected traffic across both revisions, got %v", seen)
	}
}
