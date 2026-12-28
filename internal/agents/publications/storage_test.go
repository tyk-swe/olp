package publications_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/prompts"
)

type publicationTx struct {
	pgx.Tx
	revision string
}

func (publicationTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}
func (tx publicationTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return revisionRow(tx.revision)
}

type revisionRow string

func (row revisionRow) Scan(dest ...any) error { *dest[0].(*string) = string(row); return nil }

func TestSavingAndPublishingOwnTheirDrafts(t *testing.T) {
	project := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	priorRevision := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50608"
	nameSchema := func() *prompts.VariableSchema {
		return &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}}
	}
	current := agent.Publication{ID: project, ProjectID: project, Kind: "prompt", Name: "greeting", ETag: "original", RevisionID: &priorRevision, Draft: agent.Draft{ProjectID: project, Name: "greeting", Prompt: &prompts.Definition{Messages: []prompts.Message{{Role: "user", Content: "Hello {{name}}"}}, VariableSchema: nameSchema()}}}
	input := agent.Draft{ProjectID: project, Name: "welcome", Prompt: &prompts.Definition{Messages: []prompts.Message{{Role: "user", Content: "Welcome {{name}}"}}, VariableSchema: nameSchema()}}
	tx := publicationTx{revision: "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50609"}
	saved, err := publications.SaveDraft(t.Context(), tx, "actor", &current, "prompt", input, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID != current.ID || saved.Name != input.Name || saved.RevisionID == nil || *saved.RevisionID != priorRevision || saved.ETag == current.ETag {
		t.Fatal("saving a draft changed publication identity or lost the published revision")
	}
	if current.Name != "greeting" || current.ETag != "original" {
		t.Fatal("saving changed the caller's publication")
	}
	published, err := publications.Publish(t.Context(), tx, "actor", saved)
	if err != nil {
		t.Fatal(err)
	}
	if *published.RevisionID != tx.revision || *saved.RevisionID != priorRevision || published.ETag == saved.ETag {
		t.Fatal("publishing did not return the new revision independently")
	}
	published.Draft.Prompt.VariableSchema.Required[0] = "changed"
	if saved.Draft.Prompt.VariableSchema.Required[0] != "name" || input.Prompt.VariableSchema.Required[0] != "name" {
		t.Fatal("published and editable drafts share mutable state")
	}
	input.Prompt.VariableSchema.Required[0] = "different"
	if saved.Draft.Prompt.VariableSchema.Required[0] != "name" {
		t.Fatal("saved draft retained caller-owned input")
	}
}

type partialQueryer struct {
	pgx.Tx
	byRevision map[string]agent.Draft
	byLabel    map[string][]agent.Draft
}

type draftRow struct {
	draft agent.Draft
	err   error
}

func (r draftRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*agent.Draft) = r.draft
	return nil
}

type draftRows struct {
	pgx.Rows
	items []agent.Draft
	idx   int
}

func (r *draftRows) Close()     {}
func (r *draftRows) Err() error { return nil }
func (r *draftRows) Next() bool { r.idx++; return r.idx <= len(r.items) }
func (r *draftRows) Scan(dest ...any) error {
	*dest[0].(*agent.Draft) = r.items[r.idx-1]
	return nil
}

func (q partialQueryer) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	key := args[2].(string) + ":" + args[1].(string) + "@" + args[0].(string)
	if d, ok := q.byRevision[key]; ok {
		return draftRow{draft: d}
	}
	return draftRow{err: pgx.ErrNoRows}
}

func (q partialQueryer) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	key := args[2].(string) + ":" + args[0].(string) + "@" + args[1].(string)
	return &draftRows{items: q.byLabel[key]}, nil
}

func TestValidatePromptPartialsDepthCyclesAndOwnership(t *testing.T) {
	proj := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"
	pubRoot := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50610"
	pubA := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50611"
	pubB := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50612"
	pubC := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50613"
	pubD := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50614"
	revA := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50621"

	makeDraft := func(content string) agent.Draft {
		return agent.Draft{
			ProjectID: proj,
			Name:      "p",
			Prompt: &prompts.Definition{
				Messages:       []prompts.Message{{Role: "user", Content: content}},
				VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{}, Required: []string{}},
			},
		}
	}

	q := partialQueryer{
		byRevision: map[string]agent.Draft{
			proj + ":" + pubA + "@" + revA: makeDraft("A->{{> " + pubB + "@production}}"),
		},
		byLabel: map[string][]agent.Draft{
			proj + ":" + pubB + "@production": {makeDraft("B->{{> " + pubC + "@staging}}")},
			proj + ":" + pubC + "@staging":    {makeDraft("C")},
		},
	}

	// Depth 3 passes.
	root := makeDraft("Root->{{> " + pubA + "@" + revA + "}}")
	if err := publications.ValidatePromptPartials(t.Context(), q, pubRoot, root); err != nil {
		t.Fatalf("expected valid depth-3 partial graph, got: %v", err)
	}

	// Self-reference cycle fails.
	selfCycle := makeDraft("Self->{{> " + pubRoot + "@production}}")
	if err := publications.ValidatePromptPartials(t.Context(), q, pubRoot, selfCycle); err == nil {
		t.Fatal("expected self-cycle to be rejected")
	}

	// Missing / other-project partial fails.
	missing := makeDraft("Missing->{{> " + pubD + "@production}}")
	if err := publications.ValidatePromptPartials(t.Context(), q, pubRoot, missing); err == nil {
		t.Fatal("expected missing partial to be rejected")
	}

	// Multi-hop cycle fails (C -> Root).
	q.byLabel[proj+":"+pubC+"@staging"] = []agent.Draft{makeDraft("C->{{> " + pubRoot + "@production}}")}
	if err := publications.ValidatePromptPartials(t.Context(), q, pubRoot, root); err == nil {
		t.Fatal("expected multi-hop cycle to be rejected")
	}

	// Depth 4 fails (C -> D).
	q.byLabel[proj+":"+pubC+"@staging"] = []agent.Draft{makeDraft("C->{{> " + pubD + "@production}}")}
	q.byLabel[proj+":"+pubD+"@production"] = []agent.Draft{makeDraft("D")}
	if err := publications.ValidatePromptPartials(t.Context(), q, pubRoot, root); err == nil {
		t.Fatal("expected depth-4 partial graph to be rejected")
	}
}
