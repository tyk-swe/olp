package policy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func TestCompareInputValidate(t *testing.T) {
	t.Parallel()

	const (
		policyRevID    = "00000000-0000-0000-0000-000000000001"
		guardrailRevID = "00000000-0000-0000-0000-000000000002"
	)

	valid := func() compareInput {
		return compareInput{
			Phase:    guardrail.Input,
			Segments: []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "hello world"}},
			Targets: []compareTarget{
				{PolicyRevisionID: policyRevID},
				{GuardrailRevisionID: guardrailRevID},
				{GuardrailRevisionID: guardrailRevID, Action: guardrail.Redact},
			},
		}
	}

	if err := valid().validate(); err != nil {
		t.Fatalf("valid input returned error: %v", err)
	}

	cases := []struct {
		name  string
		field string
		edit  func(*compareInput)
	}{
		{
			name:  "invalid phase",
			field: "phase",
			edit:  func(in *compareInput) { in.Phase = "unknown" },
		},
		{
			name:  "nil segments",
			field: "segments",
			edit:  func(in *compareInput) { in.Segments = nil },
		},
		{
			name:  "duplicate segment IDs",
			field: "segments",
			edit: func(in *compareInput) {
				in.Segments = append(in.Segments, guardrails.Segment{ID: "text", Role: guardrails.User, Text: "dup"})
			},
		},
		{
			name:  "empty targets",
			field: "targets",
			edit:  func(in *compareInput) { in.Targets = nil },
		},
		{
			name:  "more than 8 targets",
			field: "targets",
			edit: func(in *compareInput) {
				in.Targets = make([]compareTarget, maxCompareTargets+1)
				for i := range in.Targets {
					in.Targets[i] = compareTarget{GuardrailRevisionID: guardrailRevID}
				}
			},
		},
		{
			name:  "target omits both ids",
			field: "targets.0",
			edit:  func(in *compareInput) { in.Targets = []compareTarget{{}} },
		},
		{
			name:  "target sets both ids",
			field: "targets.0",
			edit: func(in *compareInput) {
				in.Targets = []compareTarget{{PolicyRevisionID: policyRevID, GuardrailRevisionID: guardrailRevID}}
			},
		},
		{
			name:  "invalid policy revision uuid",
			field: "targets.0.policy_revision_id",
			edit:  func(in *compareInput) { in.Targets = []compareTarget{{PolicyRevisionID: "not-a-uuid"}} },
		},
		{
			name:  "invalid guardrail revision uuid",
			field: "targets.0.guardrail_revision_id",
			edit:  func(in *compareInput) { in.Targets = []compareTarget{{GuardrailRevisionID: "not-a-uuid"}} },
		},
		{
			name:  "invalid action on standalone check",
			field: "targets.0.action",
			edit: func(in *compareInput) {
				in.Targets = []compareTarget{{GuardrailRevisionID: guardrailRevID, Action: "destroy"}}
			},
		},
		{
			name:  "action on policy revision",
			field: "targets.0.action",
			edit: func(in *compareInput) {
				in.Targets = []compareTarget{{PolicyRevisionID: policyRevID, Action: guardrail.Block}}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := valid()
			tc.edit(&in)
			err := in.validate()
			p, ok := errors.AsType[*problem.Problem](err)
			if !ok || p.Status != http.StatusUnprocessableEntity || p.Field != tc.field {
				t.Fatalf("validate() = %v, want 422 problem on field %q", err, tc.field)
			}
		})
	}
}

func TestStandalonePinnedAuthorizationAndDefaultAction(t *testing.T) {
	t.Parallel()

	rev := fixtureRevision("00000000-0000-0000-0000-000000000010", "g-1", "builtin.regex", `{"rules":[{"id":"r1","pattern":"secret"}]}`)
	rev.ProjectID = "project-a"
	rev.Name = "Secret detector"
	rev.Revision = 3

	t.Run("unauthorized project returns authorization error", func(t *testing.T) {
		t.Parallel()
		principal := authz.Principal{
			User: authz.User{ID: "u-1", Role: "member"},
			Projects: map[string]string{
				"project-b": "member",
			},
		}
		_, err := standalonePinned(principal, rev, guardrail.Input, "")
		if !errors.Is(err, problem.NotFound) {
			t.Fatalf("error = %v, want %v", err, problem.NotFound)
		}
	})

	t.Run("authorized project builds ephemeral pinned with default block action", func(t *testing.T) {
		t.Parallel()
		principal := authz.Principal{
			User: authz.User{ID: "u-1", Role: "member"},
			Projects: map[string]string{
				"project-a": "member",
			},
		}
		pinned, err := standalonePinned(principal, rev, guardrail.Input, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pinned.Policy.ID != rev.ID || pinned.Policy.ProjectID != rev.ProjectID || len(pinned.Policy.Entries) != 1 {
			t.Fatalf("unexpected pinned policy: %+v", pinned.Policy)
		}
		entry := pinned.Policy.Entries[0]
		if entry.GuardrailID != rev.GuardrailID || entry.RevisionID != rev.ID || entry.Phase != guardrail.Input || entry.Action != guardrail.Block {
			t.Fatalf("unexpected entry: %+v", entry)
		}
		if _, ok := pinned.Definitions[rev.ID]; !ok {
			t.Fatalf("expected revision %q in definitions map", rev.ID)
		}
	})
}

func TestCompareBatchMixedTargetsAndFailureIsolation(t *testing.T) {
	t.Parallel()

	const (
		checkRevBlockID  = "00000000-0000-0000-0000-000000000101"
		checkRevRedactID = "00000000-0000-0000-0000-000000000102"
		failingCheckID   = "00000000-0000-0000-0000-000000000103"
		policyRevID      = "00000000-0000-0000-0000-000000000104"
	)

	principal := authz.Principal{AllProjects: true}
	blockRev := fixtureRevision(checkRevBlockID, "g-block", "builtin.regex", `{"rules":[{"id":"r-block","pattern":"forbidden"}]}`)
	redactRev := fixtureRevision(checkRevRedactID, "g-redact", "builtin.regex", `{"rules":[{"id":"r-redact","pattern":"token-[0-9]+","replacement":"[REDACTED]"}]}`)
	extRev := guardrails.Revision{
		ID:            failingCheckID,
		GuardrailID:   "g-ext",
		ProjectID:     "project-1",
		Name:          "Failing webhook",
		Type:          "webhook",
		Configuration: json.RawMessage(`{"endpoint":"https://guard.example.com/check","credential_ref":"00000000-0000-0000-0000-000000000999","content_egress":true}`),
		TimeoutMS:     500,
		OnError:       guardrail.FailClosed,
	}

	pinnedBlock, err := standalonePinned(principal, blockRev, guardrail.Input, guardrail.Block)
	if err != nil {
		t.Fatal(err)
	}
	pinnedRedact, err := standalonePinned(principal, redactRev, guardrail.Input, guardrail.Redact)
	if err != nil {
		t.Fatal(err)
	}
	pinnedExt, err := standalonePinned(principal, extRev, guardrail.Input, guardrail.Block)
	if err != nil {
		t.Fatal(err)
	}
	pinnedPolicy := fixturePinned(policyRevID, "never-matches", "token-[0-9]+")

	segments := []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "forbidden token-42"}}
	in := compareInput{
		Phase:    guardrail.Input,
		Segments: segments,
		Targets: []compareTarget{
			{GuardrailRevisionID: checkRevBlockID},
			{GuardrailRevisionID: checkRevRedactID, Action: guardrail.Redact},
			{GuardrailRevisionID: failingCheckID},
			{PolicyRevisionID: policyRevID},
		},
	}

	batch := []guardrails.PinnedApplication{
		{Pinned: pinnedBlock, Application: guardrails.Application{PolicyRevisionID: checkRevBlockID, Phase: guardrail.Input, Segments: segments}},
		{Pinned: pinnedRedact, Application: guardrails.Application{PolicyRevisionID: checkRevRedactID, Phase: guardrail.Input, Segments: segments}},
		{Pinned: pinnedExt, Application: guardrails.Application{PolicyRevisionID: failingCheckID, Phase: guardrail.Input, Segments: segments}},
		{Pinned: pinnedPolicy, Application: guardrails.Application{PolicyRevisionID: policyRevID, Phase: guardrail.Input, Segments: segments}},
	}

	failingExternal := guardrails.EvaluatorFunc(func(context.Context, guardrails.Revision, guardrails.Spec, guardrails.Evaluation) (guardrails.Verdict, error) {
		return guardrails.Verdict{}, errors.New("upstream timeout")
	})

	api := &API{
		evaluateBatch: func(r *http.Request, _ authz.Principal, items []guardrails.PinnedApplication) ([]guardrails.Result, error) {
			results := make([]guardrails.Result, len(items))
			for i, item := range items {
				_, engine, compileErr := item.Pinned.Compile()
				if compileErr != nil {
					results[i].Err = compileErr
					continue
				}
				engine = engine.Bind(failingExternal)
				res, evalErr := engine.Evaluate(r.Context(), guardrails.Evaluation{
					Phase:    item.Application.Phase,
					Segments: item.Application.Segments,
				}, &guardrails.Masking{})
				if evalErr != nil && !errors.Is(evalErr, guardrails.ErrBlocked) {
					res.Err = evalErr
				}
				results[i] = res
			}
			return results, nil
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/compare", nil)
	report, err := api.compareBatch(req, principal, in, batch)
	if err != nil {
		t.Fatalf("compareBatch failed: %v", err)
	}
	if len(report.Results) != 4 {
		t.Fatalf("got %d results, want 4", len(report.Results))
	}

	// Target 0: standalone block check -> blocked, default action "block", no error.
	r0 := report.Results[0]
	if r0.GuardrailRevisionID != checkRevBlockID || r0.Action != guardrail.Block || !r0.Blocked || r0.Error != "" {
		t.Fatalf("target 0 = %+v", r0)
	}
	if len(r0.Decisions) != 1 || r0.Decisions[0].Outcome != guardrail.Blocked || r0.Decisions[0].LatencyMS < 0 {
		t.Fatalf("target 0 decisions = %+v", r0.Decisions)
	}

	// Target 1: standalone redact check -> allowed, transformed segment, no error.
	r1 := report.Results[1]
	if r1.GuardrailRevisionID != checkRevRedactID || r1.Action != guardrail.Redact || r1.Blocked || r1.Error != "" {
		t.Fatalf("target 1 = %+v", r1)
	}
	if len(r1.Segments) != 1 || r1.Segments[0].Text != "forbidden [REDACTED]" {
		t.Fatalf("target 1 segments = %+v", r1.Segments)
	}

	// Target 2: external detector fails closed -> blocked with error detail, does not abort target 3.
	r2 := report.Results[2]
	if r2.GuardrailRevisionID != failingCheckID || !r2.Blocked || r2.Error == "" {
		t.Fatalf("target 2 = %+v", r2)
	}
	if len(r2.Decisions) != 1 || r2.Decisions[0].Outcome != guardrail.FailedClosed {
		t.Fatalf("target 2 decisions = %+v", r2.Decisions)
	}

	// Target 3: policy revision -> evaluated after failing target 2, redacted text.
	r3 := report.Results[3]
	if r3.PolicyRevisionID != policyRevID || r3.Action != "" || r3.Blocked || r3.Error != "" {
		t.Fatalf("target 3 = %+v", r3)
	}
	if len(r3.Segments) != 1 || r3.Segments[0].Text != "forbidden [hidden]" {
		t.Fatalf("target 3 segments = %+v", r3.Segments)
	}
}

func TestCompareBatchIsolatesTargetLevelErr(t *testing.T) {
	t.Parallel()

	const (
		firstID  = "00000000-0000-0000-0000-000000000201"
		secondID = "00000000-0000-0000-0000-000000000202"
	)

	in := compareInput{
		Phase:    guardrail.Input,
		Segments: []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "sample"}},
		Targets: []compareTarget{
			{GuardrailRevisionID: firstID},
			{GuardrailRevisionID: secondID},
		},
	}

	api := &API{
		evaluateBatch: func(*http.Request, authz.Principal, []guardrails.PinnedApplication) ([]guardrails.Result, error) {
			return []guardrails.Result{
				{Err: problem.Fail(http.StatusUnprocessableEntity, "guardrail_unavailable", "The guardrail could not be evaluated.")},
				{
					Segments: []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "sample"}},
					Decisions: []guardrail.Evidence{
						{GuardrailID: "g-2", Revision: secondID, Phase: guardrail.Input, Action: guardrail.Block, Outcome: guardrail.Passed, LatencyMS: 4},
					},
				},
			}, nil
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/compare", nil)
	report, err := api.compareBatch(req, authz.Principal{AllProjects: true}, in, make([]guardrails.PinnedApplication, 2))
	if err != nil {
		t.Fatalf("compareBatch failed: %v", err)
	}
	if report.Results[0].Error != "The guardrail could not be evaluated." || report.Results[0].Blocked {
		t.Fatalf("target 0 = %+v", report.Results[0])
	}
	if report.Results[1].Error != "" || report.Results[1].Blocked || len(report.Results[1].Decisions) != 1 || report.Results[1].Decisions[0].LatencyMS != 4 {
		t.Fatalf("target 1 = %+v", report.Results[1])
	}
}
