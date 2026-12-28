package agent

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/prompts"
)

func makePromptRevision(projectID, pubID, revID string, required []string, props map[string]prompts.VariableProperty, labels []string, weights map[string]int) Revision {
	draft := Draft{
		ProjectID: projectID,
		Name:      "support-prompt",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "user", Content: "Hello"}},
			VariableSchema: &prompts.VariableSchema{
				Type:       "object",
				Properties: props,
				Required:   required,
			},
		},
	}
	return Revision{
		ID:            revID,
		PublicationID: pubID,
		ProjectID:     projectID,
		Kind:          "prompt",
		Digest:        DraftDigest(draft),
		Definition:    draft,
		Labels:        labels,
		LabelWeights:  weights,
	}
}

func TestValidateRevisionsWeightedLabels(t *testing.T) {
	t.Parallel()
	proj := ids.New()
	pub := ids.New()
	props := map[string]prompts.VariableProperty{"name": {Type: "string"}}

	rev1 := makePromptRevision(proj, pub, ids.New(), []string{"name"}, props, []string{"production"}, map[string]int{"production": 90})
	rev2 := makePromptRevision(proj, pub, ids.New(), []string{"name"}, props, []string{"production"}, map[string]int{"production": 10})
	if err := ValidateRevisions([]Revision{rev1, rev2}); err != nil {
		t.Fatalf("expected valid 90/10 split, got error: %v", err)
	}

	// Backward compatibility: single revision without LabelWeights defaults to 100.
	legacy := makePromptRevision(proj, pub, ids.New(), []string{"name"}, props, []string{"staging"}, nil)
	if err := ValidateRevisions([]Revision{legacy}); err != nil {
		t.Fatalf("expected legacy single-revision label to be valid, got error: %v", err)
	}
	if legacy.LabelWeight("staging") != 100 {
		t.Fatalf("expected implicit weight 100, got %d", legacy.LabelWeight("staging"))
	}

	// Sum != 100 must fail.
	badRev2 := makePromptRevision(proj, pub, ids.New(), []string{"name"}, props, []string{"production"}, map[string]int{"production": 20})
	if err := ValidateRevisions([]Revision{rev1, badRev2}); err == nil {
		t.Fatal("expected error when weights sum to 110")
	}

	// Out-of-range weight must fail.
	zeroWeight := makePromptRevision(proj, pub, ids.New(), []string{"name"}, props, []string{"production"}, map[string]int{"production": 0})
	if err := ValidateRevisions([]Revision{zeroWeight}); err == nil {
		t.Fatal("expected error for zero weight")
	}
}

func TestValidatePromptVariableCompatibility(t *testing.T) {
	t.Parallel()
	proj := ids.New()
	pub := ids.New()

	r1 := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{"name": {Type: "string"}}, nil, nil)
	r2 := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{"name": {Type: "string"}, "tone": {Type: "string"}}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{r1, r2}); err != nil {
		t.Fatalf("compatible variable schemas rejected: %v", err)
	}

	rDiffReq := makePromptRevision(proj, pub, ids.New(), []string{"name", "region"}, map[string]prompts.VariableProperty{"name": {Type: "string"}, "region": {Type: "string"}}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{r1, rDiffReq}); err == nil {
		t.Fatal("expected incompatibility error when required variables differ")
	}

	rDiffType := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{"name": {Type: "number"}}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{r1, rDiffType}); err == nil {
		t.Fatal("expected incompatibility error when variable types conflict")
	}

	rEnumA := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{
		"name": {Type: "string"},
		"tone": {Type: "enum", Enum: []string{"formal", "casual"}, Default: json.RawMessage(`"formal"`)},
	}, nil, nil)
	rEnumSame := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{
		"name": {Type: "string"},
		"tone": {Type: "enum", Enum: []string{"casual", "formal"}, Default: json.RawMessage(`"formal"`)},
	}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{rEnumA, rEnumSame}); err != nil {
		t.Fatalf("expected compatible enum/default schemas to pass, got: %v", err)
	}

	rEnumDiff := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{
		"name": {Type: "string"},
		"tone": {Type: "enum", Enum: []string{"formal", "brief"}, Default: json.RawMessage(`"formal"`)},
	}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{rEnumA, rEnumDiff}); err == nil {
		t.Fatal("expected incompatibility error when enum options differ")
	}

	rDefaultDiff := makePromptRevision(proj, pub, ids.New(), []string{"name"}, map[string]prompts.VariableProperty{
		"name": {Type: "string"},
		"tone": {Type: "enum", Enum: []string{"formal", "casual"}, Default: json.RawMessage(`"casual"`)},
	}, nil, nil)
	if err := ValidatePromptVariableCompatibility([]Revision{rEnumA, rDefaultDiff}); err == nil {
		t.Fatal("expected incompatibility error when default values differ")
	}
}
