package routing

import (
	"fmt"
	"testing"

	"github.com/google/uuid"

	agentcontract "github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
)

func TestAgentSnapshotCloneAndDigest(t *testing.T) {
	id := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	d := agentcontract.Draft{ProjectID: id, Name: "greeting", Prompt: &prompts.Definition{
		Messages:       []prompts.Message{{Role: "user", Content: "Hello {{name}}"}},
		VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}},
	}}
	s := &Snapshot{AgentPublications: []agentcontract.Revision{{ID: id, PublicationID: id, ProjectID: id, Kind: "prompt", Digest: agentcontract.DraftDigest(d), Definition: d, Current: true, Labels: []string{"production"}}}}
	want, err := s.Digest()
	if err != nil {
		t.Fatal(err)
	}
	copy := s.Clone()
	copy.AgentPublications[0].Definition.Prompt.VariableSchema.Required[0] = "other"
	copy.AgentPublications[0].Labels[0] = "staging"
	if s.AgentPublications[0].Definition.Prompt.VariableSchema.Required[0] != "name" || s.AgentPublications[0].Labels[0] != "production" {
		t.Fatal("snapshot clone shares mutable publications")
	}
	got, err := copy.Digest()
	if err != nil || got == want {
		t.Fatal("publication mutation did not change serving digest", err)
	}
}

func testPromptDraft(projectID, name, content string) agentcontract.Draft {
	return agentcontract.Draft{
		ProjectID: projectID,
		Name:      name,
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "user", Content: content}},
			VariableSchema: &prompts.VariableSchema{
				Type:       "object",
				Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}},
				Required:   []string{"name"},
			},
		},
	}
}

func testToolsetDraft(projectID, name, serverID, serverRevID string) agentcontract.Draft {
	return agentcontract.Draft{
		ProjectID: projectID,
		Name:      name,
		Toolset: &agentcontract.Toolset{
			Tools: []agentcontract.Tool{{
				ServerID:      serverID,
				RevisionID:    serverRevID,
				Name:          "echo",
				Alias:         ids.ToolAlias(serverID, "echo"),
				CatalogDigest: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			}},
		},
	}
}

func testAgentDraft(projectID, name, endpoint string) agentcontract.Draft {
	return agentcontract.Draft{
		ProjectID: projectID,
		Name:      name,
		Agent: &agentcontract.Definition{
			Protocol:          "a2a-1.0.0",
			Endpoint:          endpoint,
			CardDigest:        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			PricingRevisionID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50688",
			MaxCost:           "1.00",
			ToolsetRevisions:  []string{"0192cf87-d4ab-7f2e-a8b1-c2d3e4f50699"},
		},
	}
}

func TestAgentPublicationViewLookups(t *testing.T) {
	projectA := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	projectB := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50602"
	serverID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50603"
	serverRevID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50604"

	toolsetPub := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50610"
	toolsetOldRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50611"
	toolsetCurRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50612"

	promptPub := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620"
	promptRev1 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50621"
	promptRev2 := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50622"

	agentPub := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50630"
	agentOldRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50631"
	agentCurRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50632"

	tsDraft := testToolsetDraft(projectA, "tools", serverID, serverRevID)
	pDraft1 := testPromptDraft(projectA, "greet", "Hello {{name}} v1")
	pDraft2 := testPromptDraft(projectA, "greet", "Hello {{name}} v2")
	aDraftOld := testAgentDraft(projectA, "helper", "https://old.example")
	aDraftCur := testAgentDraft(projectA, "helper", "https://cur.example")

	makeSnapshot := func() *Snapshot {
		return &Snapshot{
			Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50600", Ordinal: 1},
			AgentPublications: []agentcontract.Revision{
				{ID: toolsetOldRev, PublicationID: toolsetPub, ProjectID: projectA, Kind: "toolset", Digest: agentcontract.DraftDigest(tsDraft), Definition: tsDraft, Current: false},
				{ID: toolsetCurRev, PublicationID: toolsetPub, ProjectID: projectA, Kind: "toolset", Digest: agentcontract.DraftDigest(tsDraft), Definition: tsDraft, Current: true},
				{ID: promptRev1, PublicationID: promptPub, ProjectID: projectA, Kind: "prompt", Digest: agentcontract.DraftDigest(pDraft1), Definition: pDraft1, Current: false, Labels: []string{"production", "staging"}},
				{ID: promptRev2, PublicationID: promptPub, ProjectID: projectA, Kind: "prompt", Digest: agentcontract.DraftDigest(pDraft2), Definition: pDraft2, Current: true, Labels: []string{"production"}},
				{ID: agentOldRev, PublicationID: agentPub, ProjectID: projectA, Kind: "agent", Digest: agentcontract.DraftDigest(aDraftOld), Definition: aDraftOld, Current: false},
				{ID: agentCurRev, PublicationID: agentPub, ProjectID: projectA, Kind: "agent", Digest: agentcontract.DraftDigest(aDraftCur), Definition: aDraftCur, Current: true},
			},
		}
	}

	var nilView *View
	if _, ok := nilView.CurrentAgentPublicationID(projectA, "toolset", toolsetPub); ok {
		t.Fatal("nil view returned current publication ID")
	}
	if nilView.HasAgentPublicationRevision(projectA, "toolset", toolsetPub, toolsetCurRev) {
		t.Fatal("nil view reported revision exists")
	}
	if _, ok := nilView.FindAgentPublicationRevision(agentCurRev); ok {
		t.Fatal("nil view returned revision")
	}
	if _, ok := nilView.FindCurrentAgentPublication(projectA, "agent", agentPub); ok {
		t.Fatal("nil view returned current publication")
	}
	if _, ok := nilView.FindPromptPublication(projectA, promptPub, "", "production"); ok {
		t.Fatal("nil view returned prompt publication")
	}

	for _, compiled := range []bool{true, false} {
		name := "uncompiled"
		if compiled {
			name = "compiled"
		}
		t.Run(name, func(t *testing.T) {
			s := makeSnapshot()
			if compiled {
				if err := s.Compile(); err != nil {
					t.Fatal(err)
				}
			}
			v := s.ReadOnly()

			// CurrentAgentPublicationID
			if got, ok := v.CurrentAgentPublicationID(projectA, "toolset", toolsetPub); !ok || got != toolsetCurRev {
				t.Fatalf("CurrentAgentPublicationID = (%q, %v), want (%q, true)", got, ok, toolsetCurRev)
			}
			if _, ok := v.CurrentAgentPublicationID(projectB, "toolset", toolsetPub); ok {
				t.Fatal("CurrentAgentPublicationID crossed project boundary")
			}
			if _, ok := v.CurrentAgentPublicationID(projectA, "agent", toolsetPub); ok {
				t.Fatal("CurrentAgentPublicationID crossed kind boundary")
			}

			// HasAgentPublicationRevision
			if !v.HasAgentPublicationRevision(projectA, "toolset", toolsetPub, toolsetOldRev) {
				t.Fatal("HasAgentPublicationRevision missed historical pinned revision")
			}
			if !v.HasAgentPublicationRevision(projectA, "toolset", toolsetPub, toolsetCurRev) {
				t.Fatal("HasAgentPublicationRevision missed current revision")
			}
			if v.HasAgentPublicationRevision(projectB, "toolset", toolsetPub, toolsetCurRev) {
				t.Fatal("HasAgentPublicationRevision crossed project boundary")
			}
			if v.HasAgentPublicationRevision(projectA, "agent", toolsetPub, toolsetCurRev) {
				t.Fatal("HasAgentPublicationRevision crossed kind boundary")
			}
			if v.HasAgentPublicationRevision(projectA, "toolset", agentPub, toolsetCurRev) {
				t.Fatal("HasAgentPublicationRevision crossed publication boundary")
			}

			// FindAgentPublicationRevision
			if got, ok := v.FindAgentPublicationRevision(agentOldRev); !ok || got.ID != agentOldRev || got.Definition.Agent.Endpoint != "https://old.example" {
				t.Fatalf("FindAgentPublicationRevision(old) = (%+v, %v)", got, ok)
			}
			if _, ok := v.FindAgentPublicationRevision("0192cf87-d4ab-7f2e-a8b1-c2d3e4f50999"); ok {
				t.Fatal("FindAgentPublicationRevision matched unknown ID")
			}

			// FindCurrentAgentPublication
			if got, ok := v.FindCurrentAgentPublication(projectA, "agent", agentPub); !ok || got.ID != agentCurRev || got.Definition.Agent.Endpoint != "https://cur.example" {
				t.Fatalf("FindCurrentAgentPublication = (%+v, %v)", got, ok)
			}
			if _, ok := v.FindCurrentAgentPublication(projectB, "agent", agentPub); ok {
				t.Fatal("FindCurrentAgentPublication crossed project boundary")
			}

			// FindPromptPublication: by revision ID
			if got, ok := v.FindPromptPublication(projectA, promptPub, promptRev2, ""); !ok || got.ID != promptRev2 {
				t.Fatalf("FindPromptPublication(by rev) = (%q, %v), want %q", got.ID, ok, promptRev2)
			}
			// FindPromptPublication: by label preserves slice-order first match (promptRev1 appears before promptRev2)
			if got, ok := v.FindPromptPublication(projectA, promptPub, "", "production"); !ok || got.ID != promptRev1 {
				t.Fatalf("FindPromptPublication(by label) = (%q, %v), want %q", got.ID, ok, promptRev1)
			}
			if got, ok := v.FindPromptPublication(projectA, promptPub, "", "staging"); !ok || got.ID != promptRev1 {
				t.Fatalf("FindPromptPublication(staging) = (%q, %v), want %q", got.ID, ok, promptRev1)
			}
			// FindPromptPublication: fallback with empty revision and empty label preserves slice-order first match
			if got, ok := v.FindPromptPublication(projectA, promptPub, "", ""); !ok || got.ID != promptRev1 {
				t.Fatalf("FindPromptPublication(fallback) = (%q, %v), want %q", got.ID, ok, promptRev1)
			}
			// FindPromptPublication: revision ID + mismatched label fails
			if _, ok := v.FindPromptPublication(projectA, promptPub, promptRev2, "staging"); ok {
				t.Fatal("FindPromptPublication matched revision without requested label")
			}
			// FindPromptPublication: tenant isolation and kind isolation
			if _, ok := v.FindPromptPublication(projectB, promptPub, "", "production"); ok {
				t.Fatal("FindPromptPublication crossed project boundary")
			}
			if _, ok := v.FindPromptPublication(projectA, toolsetPub, toolsetCurRev, ""); ok {
				t.Fatal("FindPromptPublication matched non-prompt revision")
			}
		})
	}
}

func TestAgentPublicationViewLookupMutationIsolation(t *testing.T) {
	projectID := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50601"
	promptPub := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50620"
	promptRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50621"
	agentPub := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50630"
	agentRev := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50631"

	pDraft := testPromptDraft(projectID, "greet", "Hello {{name}}")
	aDraft := testAgentDraft(projectID, "helper", "https://agent.example")

	s := &Snapshot{
		Generation: Generation{ID: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50600", Ordinal: 1},
		AgentPublications: []agentcontract.Revision{
			{ID: promptRev, PublicationID: promptPub, ProjectID: projectID, Kind: "prompt", Digest: agentcontract.DraftDigest(pDraft), Definition: pDraft, Current: true, Labels: []string{"production"}},
			{ID: agentRev, PublicationID: agentPub, ProjectID: projectID, Kind: "agent", Digest: agentcontract.DraftDigest(aDraft), Definition: aDraft, Current: true},
		},
	}
	if err := s.Compile(); err != nil {
		t.Fatal(err)
	}
	wantDigest, err := s.Digest()
	if err != nil {
		t.Fatal(err)
	}
	v := s.ReadOnly()

	// Mutate result from FindPromptPublication
	gotPrompt, ok := v.FindPromptPublication(projectID, promptPub, "", "production")
	if !ok {
		t.Fatal("prompt not found")
	}
	gotPrompt.Labels[0] = "staging"
	gotPrompt.Definition.Prompt.VariableSchema.Required[0] = "mutated"
	gotPrompt.Definition.Prompt.Messages[0].Content = "mutated"

	// Mutate result from FindCurrentAgentPublication
	gotAgent, ok := v.FindCurrentAgentPublication(projectID, "agent", agentPub)
	if !ok {
		t.Fatal("agent not found")
	}
	gotAgent.Definition.Agent.Endpoint = "https://mutated.example"
	gotAgent.Definition.Agent.ToolsetRevisions[0] = "mutated"

	// Mutate result from FindAgentPublicationRevision
	gotByID, ok := v.FindAgentPublicationRevision(agentRev)
	if !ok {
		t.Fatal("agent by ID not found")
	}
	gotByID.Definition.Agent.ToolsetRevisions[0] = "mutated-again"

	// Verify View and Snapshot are completely unaffected
	recheckPrompt, ok := v.FindPromptPublication(projectID, promptPub, "", "production")
	if !ok || recheckPrompt.Labels[0] != "production" || recheckPrompt.Definition.Prompt.VariableSchema.Required[0] != "name" || recheckPrompt.Definition.Prompt.Messages[0].Content != "Hello {{name}}" {
		t.Fatalf("View prompt mutated: %+v", recheckPrompt)
	}
	recheckAgent, ok := v.FindCurrentAgentPublication(projectID, "agent", agentPub)
	if !ok || recheckAgent.Definition.Agent.Endpoint != "https://agent.example" || recheckAgent.Definition.Agent.ToolsetRevisions[0] != "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50699" {
		t.Fatalf("View agent mutated: %+v", recheckAgent)
	}
	if gotDigest, err := s.Digest(); err != nil || gotDigest != wantDigest {
		t.Fatalf("Snapshot digest changed after mutating View results: err=%v", err)
	}
	if gotViewDigest, err := v.Digest(); err != nil || gotViewDigest != wantDigest {
		t.Fatalf("View digest changed after mutating View results: err=%v", err)
	}
}

func benchmarkPublicationView(b *testing.B, count int) (*View, string, string, string, string, string, string, string) {
	b.Helper()
	projectID := uuid.NewString()
	serverID := uuid.NewString()
	serverRevID := uuid.NewString()
	revisions := make([]agentcontract.Revision, 0, count)

	// Fill count-3 background revisions across other tenants
	bgDraft := testPromptDraft(projectID, "bg", "Hello {{name}}")
	bgDigest := agentcontract.DraftDigest(bgDraft)
	for i := 0; i < count-3; i++ {
		pubID := uuid.NewString()
		revisions = append(revisions, agentcontract.Revision{
			ID:            uuid.NewString(),
			PublicationID: pubID,
			ProjectID:     projectID,
			Kind:          "prompt",
			Digest:        bgDigest,
			Definition:    bgDraft,
			Current:       true,
			Labels:        []string{"production"},
		})
	}

	// Place target toolset, prompt, and agent at the tail of the slice
	toolsetPub := uuid.NewString()
	toolsetRev := uuid.NewString()
	tsDraft := testToolsetDraft(projectID, "target-toolset", serverID, serverRevID)
	revisions = append(revisions, agentcontract.Revision{
		ID:            toolsetRev,
		PublicationID: toolsetPub,
		ProjectID:     projectID,
		Kind:          "toolset",
		Digest:        agentcontract.DraftDigest(tsDraft),
		Definition:    tsDraft,
		Current:       true,
	})

	promptPub := uuid.NewString()
	promptRev := uuid.NewString()
	pDraft := testPromptDraft(projectID, "target-prompt", "Hello {{name}}")
	revisions = append(revisions, agentcontract.Revision{
		ID:            promptRev,
		PublicationID: promptPub,
		ProjectID:     projectID,
		Kind:          "prompt",
		Digest:        agentcontract.DraftDigest(pDraft),
		Definition:    pDraft,
		Current:       true,
		Labels:        []string{"production"},
	})

	agentPub := uuid.NewString()
	agentRev := uuid.NewString()
	aDraft := testAgentDraft(projectID, "target-agent", "https://agent.example")
	revisions = append(revisions, agentcontract.Revision{
		ID:            agentRev,
		PublicationID: agentPub,
		ProjectID:     projectID,
		Kind:          "agent",
		Digest:        agentcontract.DraftDigest(aDraft),
		Definition:    aDraft,
		Current:       true,
	})

	s := &Snapshot{
		Generation:        Generation{ID: uuid.NewString(), Ordinal: 1},
		AgentPublications: revisions,
	}
	if err := s.Compile(); err != nil {
		b.Fatal(err)
	}
	return s.ReadOnly(), projectID, toolsetPub, toolsetRev, promptPub, promptRev, agentPub, agentRev
}

func BenchmarkAgentPublicationViewLookups(b *testing.B) {
	for _, count := range []int{10, 8192} {
		view, projectID, toolsetPub, toolsetRev, promptPub, promptRev, agentPub, agentRev := benchmarkPublicationView(b, count)

		b.Run(fmt.Sprintf("CurrentAgentPublicationID/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				id, ok := view.CurrentAgentPublicationID(projectID, "toolset", toolsetPub)
				if !ok || id != toolsetRev {
					b.Fatal("unexpected lookup result")
				}
			}
		})

		b.Run(fmt.Sprintf("HasAgentPublicationRevision/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if !view.HasAgentPublicationRevision(projectID, "toolset", toolsetPub, toolsetRev) {
					b.Fatal("unexpected lookup result")
				}
			}
		})

		b.Run(fmt.Sprintf("FindPromptPublication_ByLabel/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rev, ok := view.FindPromptPublication(projectID, promptPub, "", "production")
				if !ok || rev.ID != promptRev {
					b.Fatal("unexpected lookup result")
				}
			}
		})

		b.Run(fmt.Sprintf("FindPromptPublication_ByRevision/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rev, ok := view.FindPromptPublication(projectID, promptPub, promptRev, "")
				if !ok || rev.ID != promptRev {
					b.Fatal("unexpected lookup result")
				}
			}
		})

		b.Run(fmt.Sprintf("FindCurrentAgentPublication/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rev, ok := view.FindCurrentAgentPublication(projectID, "agent", agentPub)
				if !ok || rev.ID != agentRev {
					b.Fatal("unexpected lookup result")
				}
			}
		})

		b.Run(fmt.Sprintf("FindAgentPublicationRevision/%d", count), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rev, ok := view.FindAgentPublicationRevision(agentRev)
				if !ok || rev.ID != agentRev {
					b.Fatal("unexpected lookup result")
				}
			}
		})
	}
}
