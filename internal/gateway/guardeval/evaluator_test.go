package guardeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/plugin/abi"
)

func TestApplyAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		refuse        bool
		tokens        int64
		want          error
	}{
		{"foreign", "other", false, 0, guardrails.ErrSurface},
		{"limited", "p", true, 2, fault.Overloaded},
		{"allowed", "p", false, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reserved int64
			var dispatched, recorded bool
			session := Session{
				Available: true, APIKey: true, ProjectID: &tc.project,
				RequestID: func() string { return "request" },
				Bind:      func(e *guardrails.Engine) *guardrails.Engine { return e },
				Reserve: func(ctx context.Context, n int64) *fault.Error {
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("unbounded evaluation")
					}
					reserved = n
					if tc.refuse {
						return fault.Overloaded
					}
					return nil
				},
				Dispatched: func() { dispatched = true },
				Record:     func([]guardrail.Evidence) { recorded = true },
			}
			in := guardrails.Application{Phase: guardrail.Input, Segments: []guardrails.Segment{{Text: "éé"}, {Text: "x"}}}
			pinned := guardrails.Pinned{Policy: guardrails.PolicyRevision{ProjectID: "p"}}
			result, err := Apply(t.Context(), session, in, pinned.Compile)
			if !errors.Is(err, tc.want) || dispatched != (tc.want == nil) || recorded != dispatched || reserved != tc.tokens {
				t.Fatalf("reserved %d dispatched %t recorded %t error %v", reserved, dispatched, recorded, err)
			}
			if err == nil && (len(result.Segments) != 2 || result.Segments[1].Text != "x") {
				t.Fatal(result)
			}
		})
	}
}

type pluginHost func(string, abi.GuardrailRequest) (abi.GuardrailVerdict, error)

func (h pluginHost) Guardrail(_ context.Context, v string, r abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
	return h(v, r)
}

func TestPluginToolContextAndFailures(t *testing.T) {
	t.Parallel()
	host := pluginHost(func(version string, r abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
		if len(r.Segments) != 1 ||
			!r.Segments[0].Untrusted ||
			r.Segments[0].ToolName != "lookup" ||
			r.Segments[0].Text != "value" ||
			r.Route != "route" ||
			r.Guardrail != "policy" {
			t.Fatalf("plugin request %+v", r)
		}
		if version != "active" {
			return abi.GuardrailVerdict{}, errors.New("private failure")
		}
		return abi.GuardrailVerdict{Action: "block", Categories: []string{"sensitive"}}, nil
	})
	var caller guardrails.Caller
	b := NewBinder(nil, host, func(c guardrails.Caller) guardrails.Evaluator { caller = c; return nil })
	b.Bind(new(State), new(guardrails.Engine), nil, nil)
	evaluation := guardrails.Evaluation{Route: "route", Segments: []guardrails.Segment{{Untrusted: true, ToolName: "lookup", Text: "value"}}}
	check := func(version string) (guardrails.Verdict, error) {
		return caller.Plugin(t.Context(), guardrails.Revision{Name: "policy"}, guardrails.PluginSpec{Version: version}, evaluation)
	}
	v, err := check("active")
	if err != nil || !v.Flagged() || len(v.Categories()) != 1 || v.Categories()[0] != "sensitive" {
		t.Fatal(v, err)
	}
	if _, err := check("missing"); !errors.Is(err, guardrails.ErrSurface) {
		t.Fatal(err)
	}
}

func TestAttemptEvidenceIsolation(t *testing.T) {
	t.Parallel()
	s := new(State)
	input := []guardrail.Evidence{{GuardrailID: "g", Phase: guardrail.Input}}
	output := []guardrail.Evidence{{GuardrailID: "g", Phase: guardrail.Output, LatencyMS: 3}}
	s.Record(input)
	s.StartAttempt(input)
	s.Record(output)
	first := s.FinishAttempt()
	s.StartAttempt(nil)
	s.Record(output)
	second := s.FinishAttempt()
	all := s.Evidence()
	if len(first) != 2 || len(second) != 1 || len(all) != 2 || first[1].LatencyMS != 3 || second[0].Phase != guardrail.Output || all[1].LatencyMS != 6 {
		t.Fatal(first, second, all)
	}
}

func TestEvaluateGuardrailsBatchPrecompiledAndFallback(t *testing.T) {
	t.Parallel()

	blockRev := guardrails.Revision{
		ID: "rev-block", GuardrailID: "g-block", ProjectID: "p", Type: "builtin.regex",
		Configuration: json.RawMessage(`{"rules":[{"id":"r1","pattern":"blocked-word"}]}`),
		TimeoutMS:     1000, OnError: guardrail.FailClosed,
	}
	precompiledPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-precompiled", ProjectID: "p",
			Entries: []guardrails.Entry{{GuardrailID: "g-block", RevisionID: "rev-block", Phase: guardrail.Input, Action: guardrail.Block}},
		},
		Definitions: map[string]guardrails.Revision{"rev-block": blockRev},
	}
	_, precompiledEngine, err := precompiledPinned.Compile()
	if err != nil {
		t.Fatal(err)
	}

	redactRev := guardrails.Revision{
		ID: "rev-redact", GuardrailID: "g-redact", ProjectID: "p", Type: "builtin.regex",
		Configuration: json.RawMessage(`{"rules":[{"id":"r2","pattern":"secret-[0-9]+","replacement":"[hidden]"}]}`),
		TimeoutMS:     1000, OnError: guardrail.FailClosed,
	}
	fallbackPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-fallback", ProjectID: "p",
			Entries: []guardrails.Entry{{GuardrailID: "g-redact", RevisionID: "rev-redact", Phase: guardrail.Input, Action: guardrail.Redact}},
		},
		Definitions: map[string]guardrails.Revision{"rev-redact": redactRev},
	}
	emptyPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{ID: "pol-empty", ProjectID: "p"},
	}

	// Uncompilable Pinned with precompiled Engine proves item.Engine is used instead of item.Pinned.Compile().
	uncompilablePinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-precompiled", ProjectID: "p",
			Entries: []guardrails.Entry{{GuardrailID: "missing", RevisionID: "missing", Phase: guardrail.Input, Action: guardrail.Block}},
		},
	}

	var boundEngines []*guardrails.Engine
	eval := Evaluator{
		Gate:  ingress.NewGate(nil, concurrency.NewPool(1), nil, 0, time.Now),
		Ready: func() bool { return true },
		OpenPinned: func(context.Context, Member) (Session, func(*fault.Error)) {
			return Session{
				Available: true,
				RequestID: func() string { return "req-1" },
				Bind: func(e *guardrails.Engine) *guardrails.Engine {
					boundEngines = append(boundEngines, e)
					return e
				},
				Dispatched: func() {},
				Record:     func([]guardrail.Evidence) {},
			}, func(*fault.Error) {}
		},
	}

	batch := []guardrails.PinnedApplication{
		{
			Pinned: uncompilablePinned,
			Engine: precompiledEngine,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-precompiled",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "contains blocked-word"}},
			},
		},
		{
			Pinned: fallbackPinned,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-fallback",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "code secret-42"}},
			},
		},
		{
			Pinned: emptyPinned,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-empty",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "plain text"}},
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/run-fixtures", nil)
	results, err := eval.EvaluateGuardrailsBatch(req, Member{}, batch)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 || len(boundEngines) != 3 {
		t.Fatalf("got %d results and %d bound engines, want 3", len(results), len(boundEngines))
	}
	if boundEngines[0] != precompiledEngine {
		t.Fatalf("item 0 bound engine = %p, want precompiled %p", boundEngines[0], precompiledEngine)
	}
	if boundEngines[1] == nil || boundEngines[1] == precompiledEngine {
		t.Fatalf("item 1 bound engine = %p, want freshly compiled non-nil engine", boundEngines[1])
	}
	if boundEngines[2] != nil {
		t.Fatalf("item 2 bound engine = %p, want nil for empty policy", boundEngines[2])
	}
	if !slices.ContainsFunc(results[0].Decisions, func(e guardrail.Evidence) bool { return e.Outcome == guardrail.Blocked }) {
		t.Fatalf("item 0 expected blocked decision, got %+v", results[0].Decisions)
	}
	if !results[1].Changed || len(results[1].Segments) != 1 || results[1].Segments[0].Text != "code [hidden]" {
		t.Fatalf("item 1 expected redacted text, got %+v", results[1])
	}
	if results[2].Changed || len(results[2].Segments) != 1 || results[2].Segments[0].Text != "plain text" {
		t.Fatalf("item 2 expected unchanged text, got %+v", results[2])
	}
}

func TestEvaluateGuardrailsBatchIsolatesPerTargetErrorsAndProjectBoundary(t *testing.T) {
	t.Parallel()

	okRev := guardrails.Revision{
		ID: "rev-ok", GuardrailID: "g-ok", ProjectID: "project-1", Type: "builtin.regex",
		Configuration: json.RawMessage(`{"rules":[{"id":"r1","pattern":"blocked-word"}]}`),
		TimeoutMS:     1000, OnError: guardrail.FailClosed,
	}
	okPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-ok", ProjectID: "project-1",
			Entries: []guardrails.Entry{{GuardrailID: "g-ok", RevisionID: "rev-ok", Phase: guardrail.Input, Action: guardrail.Block}},
		},
		Definitions: map[string]guardrails.Revision{"rev-ok": okRev},
	}
	otherProjectRev := guardrails.Revision{
		ID: "rev-other", GuardrailID: "g-other", ProjectID: "project-2", Type: "builtin.regex",
		Configuration: json.RawMessage(`{"rules":[{"id":"r2","pattern":"secret"}]}`),
		TimeoutMS:     1000, OnError: guardrail.FailClosed,
	}
	otherProjectPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-other", ProjectID: "project-2",
			Entries: []guardrails.Entry{{GuardrailID: "g-other", RevisionID: "rev-other", Phase: guardrail.Input, Action: guardrail.Block}},
		},
		Definitions: map[string]guardrails.Revision{"rev-other": otherProjectRev},
	}
	brokenPinned := guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: "pol-broken", ProjectID: "project-1",
			Entries: []guardrails.Entry{{GuardrailID: "missing", RevisionID: "missing", Phase: guardrail.Input, Action: guardrail.Block}},
		},
	}

	callerProject := "project-1"
	eval := Evaluator{
		Gate:  ingress.NewGate(nil, concurrency.NewPool(1), nil, 0, time.Now),
		Ready: func() bool { return true },
		OpenPinned: func(context.Context, Member) (Session, func(*fault.Error)) {
			return Session{
				Available:  true,
				APIKey:     true,
				ProjectID:  &callerProject,
				RequestID:  func() string { return "req-compare" },
				Bind:       func(e *guardrails.Engine) *guardrails.Engine { return e },
				Reserve:    func(context.Context, int64) *fault.Error { return nil },
				Dispatched: func() {},
				Record:     func([]guardrail.Evidence) {},
			}, func(*fault.Error) {}
		},
	}

	batch := []guardrails.PinnedApplication{
		{
			Pinned: brokenPinned,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-broken",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "contains blocked-word"}},
			},
		},
		{
			Pinned: otherProjectPinned,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-other",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "contains blocked-word"}},
			},
		},
		{
			Pinned: okPinned,
			Application: guardrails.Application{
				PolicyRevisionID: "pol-ok",
				Phase:            guardrail.Input,
				Segments:         []guardrails.Segment{{ID: "text", Role: guardrails.User, Text: "contains blocked-word"}},
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/guardrails/compare", nil)
	results, err := eval.EvaluateGuardrailsBatch(req, Member{}, batch)
	if err != nil {
		t.Fatalf("expected isolated per-target errors, got batch error: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}
	if results[0].Err == nil {
		t.Fatal("expected item 0 to record compile error")
	}
	if results[1].Err == nil {
		t.Fatal("expected item 1 to fail API key project boundary check")
	}
	if results[2].Err != nil {
		t.Fatalf("expected item 2 to succeed despite earlier failures, got %v", results[2].Err)
	}
	if !slices.ContainsFunc(results[2].Decisions, func(e guardrail.Evidence) bool { return e.Outcome == guardrail.Blocked }) {
		t.Fatalf("expected item 2 blocked decision, got %+v", results[2].Decisions)
	}
}

func benchmarkPinnedPolicy(revisionID string, wordOffset int) guardrails.Pinned {
	words := make([]string, 64)
	for i := range words {
		words[i] = fmt.Sprintf("forbidden-term-%d", wordOffset+i)
	}
	kwConfig, _ := json.Marshal(struct {
		Words       []string `json:"words"`
		Replacement string   `json:"replacement"`
	}{Words: words, Replacement: "[KW]"})
	kwRev := guardrails.Revision{
		ID: revisionID + "-kw", GuardrailID: "g-kw", ProjectID: "p", Type: "builtin.keywords",
		Configuration: kwConfig, TimeoutMS: 1000, OnError: guardrail.FailClosed,
	}
	rxRev := guardrails.Revision{
		ID: revisionID + "-rx", GuardrailID: "g-rx", ProjectID: "p", Type: "builtin.regex",
		Configuration: json.RawMessage(`{"rules":[{"id":"r1","pattern":"secret-[0-9]{4,}","replacement":"[RX]"},{"id":"r2","pattern":"token_[a-zA-Z0-9]{8,}","replacement":"[TOK]"}]}`),
		TimeoutMS:     1000, OnError: guardrail.FailClosed,
	}
	return guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			ID: revisionID, PolicyID: "pol-1", ProjectID: "p",
			Entries: []guardrails.Entry{
				{GuardrailID: "g-kw", RevisionID: kwRev.ID, Phase: guardrail.Input, Action: guardrail.Block},
				{GuardrailID: "g-rx", RevisionID: rxRev.ID, Phase: guardrail.Input, Action: guardrail.Redact},
				{GuardrailID: "g-kw", RevisionID: kwRev.ID, Phase: guardrail.Output, Action: guardrail.Block},
				{GuardrailID: "g-rx", RevisionID: rxRev.ID, Phase: guardrail.Output, Action: guardrail.Redact},
			},
		},
		Definitions: map[string]guardrails.Revision{kwRev.ID: kwRev, rxRev.ID: rxRev},
	}
}

func BenchmarkEvaluateGuardrailsBatch(b *testing.B) {
	baseline := benchmarkPinnedPolicy("rev-base", 0)
	candidate := benchmarkPinnedPolicy("rev-cand", 10)
	_, baseEngine, err := baseline.Compile()
	if err != nil {
		b.Fatal(err)
	}
	_, candEngine, err := candidate.Compile()
	if err != nil {
		b.Fatal(err)
	}

	makeBatch := func(precompiled bool) []guardrails.PinnedApplication {
		batch := make([]guardrails.PinnedApplication, 0, 64)
		for i := range 32 {
			phase := guardrail.Input
			role := guardrails.User
			if i%2 == 1 {
				phase = guardrail.Output
				role = guardrails.Assistant
			}
			text := fmt.Sprintf("fixture %d with secret-12345 and benign content", i)
			var bEng, cEng *guardrails.Engine
			if precompiled {
				bEng = baseEngine
				cEng = candEngine
			}
			batch = append(batch,
				guardrails.PinnedApplication{
					Pinned: baseline,
					Engine: bEng,
					Application: guardrails.Application{
						PolicyRevisionID: baseline.Policy.ID, Phase: phase,
						Segments: []guardrails.Segment{{ID: "text", Role: role, Text: text}},
					},
				},
				guardrails.PinnedApplication{
					Pinned: candidate,
					Engine: cEng,
					Application: guardrails.Application{
						PolicyRevisionID: candidate.Policy.ID, Phase: phase,
						Segments: []guardrails.Segment{{ID: "text", Role: role, Text: text}},
					},
				},
			)
		}
		return batch
	}

	eval := Evaluator{
		Gate:  ingress.NewGate(nil, concurrency.NewPool(1), nil, 0, time.Now),
		Ready: func() bool { return true },
		OpenPinned: func(context.Context, Member) (Session, func(*fault.Error)) {
			return Session{
				Available:  true,
				RequestID:  func() string { return "bench-req" },
				Bind:       func(e *guardrails.Engine) *guardrails.Engine { return e },
				Dispatched: func() {},
				Record:     func([]guardrail.Evidence) {},
			}, func(*fault.Error) {}
		},
	}
	req := httptest.NewRequestWithContext(b.Context(), http.MethodPost, "/api/v1/guardrails/run-fixtures", nil)

	for _, tc := range []struct {
		name        string
		precompiled bool
	}{
		{name: "uncached", precompiled: false},
		{name: "precompiled", precompiled: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			batch := makeBatch(tc.precompiled)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := eval.EvaluateGuardrailsBatch(req, Member{}, batch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
