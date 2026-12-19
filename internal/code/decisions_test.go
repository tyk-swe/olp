package code_test

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/code"
)

func TestChooseCandidateKeepsTreeThenAvailabilityThenScoreOrder(t *testing.T) {
	candidates := []code.Candidate{
		{AccountID: "b", Available: true, Position: 2, Score: 100},
		{AccountID: "a", Available: false, Cooldown: true, Position: 1, Score: 1},
	}
	chosen, ok := code.ChooseCandidate(candidates)
	if !ok || chosen.AccountID != "a" {
		t.Fatalf("tree position must dominate availability and score, got %+v ok=%v", chosen, ok)
	}

	scored := []code.Candidate{
		{AccountID: "b", Available: true, Position: 7, Score: 2},
		{AccountID: "a", Available: true, Position: 7, Score: 2},
		{AccountID: "c", Available: false, Position: 7, Score: 99},
	}
	chosen, ok = code.ChooseCandidate(scored)
	if !ok || chosen.AccountID != "a" {
		t.Fatalf("availability then score then smallest account id must win, got %+v ok=%v", chosen, ok)
	}
	if _, ok = code.ChooseCandidate(nil); ok {
		t.Fatal("empty candidate set must not choose")
	}

	tiered := []code.Candidate{
		{AccountID: "pressured-high-score", Available: true, Position: 7, PressureTier: 2, Score: 1000},
		{AccountID: "fresh-low-score", Available: true, Position: 7, PressureTier: 0, Score: 1},
		{AccountID: "pinned-pressured", Available: true, Position: 1, PressureTier: 3, Score: 0.1},
	}
	chosen, ok = code.ChooseCandidate(tiered)
	if !ok || chosen.AccountID != "pinned-pressured" {
		t.Fatalf("position must beat pressure tier, got %+v ok=%v", chosen, ok)
	}
	chosen, ok = code.ChooseCandidate(tiered[:2])
	if !ok || chosen.AccountID != "fresh-low-score" {
		t.Fatalf("lower pressure tier must beat score at same position, got %+v ok=%v", chosen, ok)
	}
}

func TestSkippedAccountsNameWhyEachOtherCandidateLost(t *testing.T) {
	candidates := []code.Candidate{
		{AccountID: "chosen", Available: true, Position: 1, Score: 5},
		{AccountID: "cooling", Available: false, Cooldown: true, Position: 9, Score: 9},
		{AccountID: "exhausted", Available: false, Position: 9, Score: 9},
		{AccountID: "later-tree", Available: true, Position: 2, Score: 9},
		{AccountID: "outsider", Available: true, Position: 9, Score: 9},
		{AccountID: "same-tier", Available: true, Position: 1, Score: 1},
	}
	chosen, ok := code.ChooseCandidate(candidates)
	if !ok || chosen.AccountID != "chosen" {
		t.Fatalf("chosen = %+v ok=%v", chosen, ok)
	}
	skipped := code.SkippedAccounts(candidates, chosen)
	want := map[string]code.SkipClass{
		"cooling":    code.SkipCooldown,
		"exhausted":  code.SkipUnavailable,
		"later-tree": code.SkipTree,
		"outsider":   code.SkipTree,
		"same-tier":  code.SkipWeight,
	}
	if len(skipped) != len(want) {
		t.Fatalf("skipped = %+v", skipped)
	}
	previous := ""
	for _, entry := range skipped {
		if want[entry.AccountID] != entry.Class {
			t.Fatalf("skipped %s class = %q, want %q (all %+v)", entry.AccountID, entry.Class, want[entry.AccountID], skipped)
		}
		if entry.AccountID <= previous {
			t.Fatalf("skipped must be ordered by account id: %+v", skipped)
		}
		previous = entry.AccountID
	}
}

func TestSkippedAccountsEmptyForSinglePinnedCandidate(t *testing.T) {
	candidates := []code.Candidate{{AccountID: "pinned", Available: true}}
	chosen, ok := code.ChooseCandidate(candidates)
	if !ok {
		t.Fatal("single candidate must choose")
	}
	if skipped := code.SkippedAccounts(candidates, chosen); len(skipped) != 0 {
		t.Fatalf("pinned evaluation must skip nobody, got %+v", skipped)
	}
}

func TestDecisionValidateRejectsContentFreeInvariantBreaks(t *testing.T) {
	valid := code.Decision{
		AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen,
		Skipped: []code.SkippedAccount{{AccountID: "other", Class: code.SkipWeight}},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid decision rejected: %v", err)
	}
	connection := code.Decision{ChosenAccountID: "chosen", Reason: code.DecisionConnection}
	if err := connection.Validate(); err != nil {
		t.Fatalf("connection decision without attempt rejected: %v", err)
	}
	recovered := code.Decision{
		AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen,
		RecoveryEnvelope: new("codex_usage_limit_reached"), RecoveryOrdinal: new(1),
	}
	if err := recovered.Validate(); err != nil {
		t.Fatalf("recovery decision rejected: %v", err)
	}
	cases := map[string]code.Decision{
		"unknown reason":              {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: "guessed"},
		"unknown class":               {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, Skipped: []code.SkippedAccount{{AccountID: "other", Class: "prompt_body"}}},
		"chosen also skip":            {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionPin, Skipped: []code.SkippedAccount{{AccountID: "chosen", Class: code.SkipTree}}},
		"duplicate skip":              {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, Skipped: []code.SkippedAccount{{AccountID: "other", Class: code.SkipTree}, {AccountID: "other", Class: code.SkipWeight}}},
		"bad ordinal":                 {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, RecoveryOrdinal: new(0)},
		"chosen without attempt":      {ChosenAccountID: "chosen", Reason: code.DecisionChosen},
		"pin without attempt":         {ChosenAccountID: "chosen", Reason: code.DecisionPin},
		"connection with attempt":     {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionConnection},
		"envelope uppercase":          {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, RecoveryEnvelope: new("Codex_usage_limit_reached")},
		"envelope free text":          {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, RecoveryEnvelope: new("raw error body")},
		"envelope leading underscore": {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, RecoveryEnvelope: new("_usage_limit_reached")},
		"envelope too long":           {AttemptID: new("attempt"), ChosenAccountID: "chosen", Reason: code.DecisionChosen, RecoveryEnvelope: new(strings.Repeat("a", 101))},
	}
	for name, decision := range cases {
		if err := decision.Validate(); err == nil {
			t.Fatalf("%s accepted: %+v", name, decision)
		}
	}
}
