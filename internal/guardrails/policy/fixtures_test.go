package policy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails"
)

func fixtureRevision(id, guardrailID string, kind guardrails.Kind, configuration string) guardrails.Revision {
	return guardrails.Revision{ID: id, GuardrailID: guardrailID, ProjectID: "project-1", Type: kind, Configuration: json.RawMessage(configuration), TimeoutMS: 1000, OnError: guardrail.FailClosed}
}

func fixturePinned(policyRevisionID, blockPattern, redactPattern string) guardrails.Pinned {
	suffix := strings.TrimPrefix(policyRevisionID, "policy-rev-")
	block := fixtureRevision("block-rev-"+suffix, "block-def", "builtin.regex", `{"rules":[{"id":"block-rule","pattern":"`+blockPattern+`"}]}`)
	redact := fixtureRevision("redact-rev-"+suffix, "redact-def", "builtin.regex", `{"rules":[{"id":"redact-rule","pattern":"`+redactPattern+`","replacement":"[hidden]"}]}`)
	entries := []guardrails.Entry{
		{GuardrailID: "block-def", RevisionID: block.ID, Phase: guardrail.Input, Action: guardrail.Block},
		{GuardrailID: "redact-def", RevisionID: redact.ID, Phase: guardrail.Input, Action: guardrail.Redact},
		{GuardrailID: "block-def", RevisionID: block.ID, Phase: guardrail.Output, Action: guardrail.Block},
		{GuardrailID: "redact-def", RevisionID: redact.ID, Phase: guardrail.Output, Action: guardrail.Redact},
	}
	return guardrails.Pinned{
		Policy:      guardrails.PolicyRevision{ID: policyRevisionID, PolicyID: "policy-1", ProjectID: "project-1", Entries: entries},
		Definitions: map[string]guardrails.Revision{block.ID: block, redact.ID: redact},
	}
}

func directBatchEvaluator(r *http.Request, _ authz.Principal, batch []guardrails.PinnedApplication) ([]guardrails.Result, error) {
	results := make([]guardrails.Result, 0, len(batch))
	for _, item := range batch {
		_, engine, err := item.Pinned.Compile()
		if err != nil {
			return nil, err
		}
		result, err := engine.Evaluate(r.Context(), guardrails.Evaluation{Phase: item.Application.Phase, Segments: item.Application.Segments}, &guardrails.Masking{})
		if err != nil && !errors.Is(err, guardrails.ErrBlocked) {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

func fixtureSuite() []guardrailFixture {
	redacted := "code [hidden] end"
	return []guardrailFixture{
		{ID: "allow-case", Phase: guardrail.Input, Text: new("a friendly note"), Expected: outcomeAllow},
		{ID: "block-case", Phase: guardrail.Input, Text: new("a blocked-word here"), Expected: outcomeBlock},
		{ID: "redact-case", Phase: guardrail.Input, Text: new("code secret-123 end"), Expected: outcomeRedact, ExpectedRedactedText: &redacted},
		{ID: "output-block-case", Phase: guardrail.Output, Text: new("a blocked-word here"), Expected: outcomeBlock},
	}
}

func TestRunFixtureSuitePassesAndRepeats(t *testing.T) {
	api := &API{evaluateBatch: directBatchEvaluator}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/run-fixtures", nil)
	baseline := fixturePinned("policy-rev-base", "blocked-word", "secret-[0-9]+")
	candidate := fixturePinned("policy-rev-candidate", "blocked-word", "secret-[0-9]+")
	first, err := api.runFixtureSuite(request, authz.Principal{}, baseline, candidate, fixtureSuite())
	if err != nil {
		t.Fatal(err)
	}
	if !first.Passed || len(first.Results) != 4 {
		t.Fatalf("report = %+v", first)
	}
	for _, result := range first.Results {
		if !result.Baseline.Matched || !result.Candidate.Matched || !result.Passed {
			t.Fatalf("result = %+v", result)
		}
	}
	second, err := api.runFixtureSuite(request, authz.Principal{}, baseline, candidate, fixtureSuite())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeat differs, first = %+v, second = %+v", first, second)
	}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"friendly", "blocked-word", "secret-123", "[hidden]", "secret-[0-9]"} {
		if strings.Contains(string(raw), hidden) {
			t.Fatalf("report contains %q in %s", hidden, raw)
		}
	}
}

func TestRunFixtureSuiteReusesPrecompiledEngines(t *testing.T) {
	t.Run("distinct revisions", func(t *testing.T) {
		var captured []guardrails.PinnedApplication
		api := &API{evaluateBatch: func(r *http.Request, p authz.Principal, batch []guardrails.PinnedApplication) ([]guardrails.Result, error) {
			captured = batch
			return directBatchEvaluator(r, p, batch)
		}}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/run-fixtures", nil)
		baseline := fixturePinned("policy-rev-base", "blocked-word", "secret-[0-9]+")
		candidate := fixturePinned("policy-rev-candidate", "blocked-word", "secret-[0-9]+")
		if _, err := api.runFixtureSuite(request, authz.Principal{}, baseline, candidate, fixtureSuite()); err != nil {
			t.Fatal(err)
		}
		if len(captured) != 8 {
			t.Fatalf("batch len = %d, want 8", len(captured))
		}
		baseEngine := captured[0].Engine
		candEngine := captured[1].Engine
		if baseEngine == nil || candEngine == nil {
			t.Fatalf("expected non-nil engines, got base=%v cand=%v", baseEngine, candEngine)
		}
		if baseEngine == candEngine {
			t.Fatal("distinct revisions unexpectedly shared the same engine pointer")
		}
		for i := 0; i < len(captured); i += 2 {
			if captured[i].Engine != baseEngine {
				t.Fatalf("batch[%d].Engine = %p, want baseline engine %p", i, captured[i].Engine, baseEngine)
			}
			if captured[i+1].Engine != candEngine {
				t.Fatalf("batch[%d].Engine = %p, want candidate engine %p", i+1, captured[i+1].Engine, candEngine)
			}
		}
	})

	t.Run("same revision", func(t *testing.T) {
		var captured []guardrails.PinnedApplication
		api := &API{evaluateBatch: func(r *http.Request, p authz.Principal, batch []guardrails.PinnedApplication) ([]guardrails.Result, error) {
			captured = batch
			return directBatchEvaluator(r, p, batch)
		}}
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/run-fixtures", nil)
		same := fixturePinned("policy-rev-same", "blocked-word", "secret-[0-9]+")
		if _, err := api.runFixtureSuite(request, authz.Principal{}, same, same, fixtureSuite()); err != nil {
			t.Fatal(err)
		}
		if len(captured) != 8 {
			t.Fatalf("batch len = %d, want 8", len(captured))
		}
		shared := captured[0].Engine
		if shared == nil {
			t.Fatal("expected non-nil shared engine")
		}
		for i, item := range captured {
			if item.Engine != shared {
				t.Fatalf("batch[%d].Engine = %p, want shared engine %p", i, item.Engine, shared)
			}
		}
	})
}

func TestPolicyRequiresAnEntriesArray(t *testing.T) {
	read := func(body string) (input, error) {
		return decode(httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", strings.NewReader(body)))
	}
	for _, body := range []string{`{"name":"sample"}`, `{"name":"sample","entries":null}`} {
		_, err := read(body)
		if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != http.StatusUnprocessableEntity || p.Field != "entries" {
			t.Errorf("policy %s returned %v, want an entries validation error", body, err)
		}
	}
	in, err := read(`{"name":"sample","entries":[]}`)
	if err != nil || in.Entries == nil || len(in.Entries) != 0 {
		t.Fatalf("empty policy = %+v, %v", in, err)
	}
}

func TestFixtureRunInputValidate(t *testing.T) {
	redacted := "hidden"
	valid := func() fixtureRunInput {
		return fixtureRunInput{
			BaselinePolicyRevisionID:  "00000000-0000-0000-0000-000000000001",
			CandidatePolicyRevisionID: "00000000-0000-0000-0000-000000000002",
			Synthetic:                 true,
			Fixtures:                  []guardrailFixture{{ID: "case-1", Phase: guardrail.Input, Text: new(""), Expected: outcomeAllow}},
		}
	}
	if err := valid().validate(); err != nil {
		t.Fatal(err)
	}
	var omitted fixtureRunInput
	if err := json.Unmarshal([]byte(`{"baseline_policy_revision_id":"00000000-0000-0000-0000-000000000001","candidate_policy_revision_id":"00000000-0000-0000-0000-000000000002","synthetic":true,"fixtures":[{"id":"case-1","phase":"input","expected":"allow"}]}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if err := omitted.validate(); err == nil {
		t.Error("fixture without text returned no error")
	}
	cases := map[string]func(*fixtureRunInput){
		"not synthetic":     func(in *fixtureRunInput) { in.Synthetic = false },
		"bad revision":      func(in *fixtureRunInput) { in.CandidatePolicyRevisionID = "candidate" },
		"streaming phase":   func(in *fixtureRunInput) { in.Fixtures[0].Phase = guardrail.OutputStream },
		"redacted on allow": func(in *fixtureRunInput) { in.Fixtures[0].ExpectedRedactedText = &redacted },
		"duplicate id":      func(in *fixtureRunInput) { in.Fixtures = append(in.Fixtures, in.Fixtures[0]) },
		"oversized text":    func(in *fixtureRunInput) { in.Fixtures[0].Text = new(strings.Repeat("x", maxFixtureTextBytes+1)) },
		"too many fixtures": func(in *fixtureRunInput) {
			for len(in.Fixtures) <= maxGuardrailFixtures {
				next := in.Fixtures[0]
				next.ID = "case-" + strings.Repeat("x", len(in.Fixtures)+1)
				in.Fixtures = append(in.Fixtures, next)
			}
		},
	}
	for name, change := range cases {
		in := valid()
		change(&in)
		if err := in.validate(); err == nil {
			t.Errorf("%s returned no error", name)
		}
	}
}
