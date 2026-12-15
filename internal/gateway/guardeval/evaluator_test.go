package guardeval

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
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

func TestModelChargesOnlyDistinctSuccessfulInputsOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	run := new(State).model(func(context.Context, guardrails.Revision, guardrails.ModelSpec, guardrails.Evaluation) (guardrails.Verdict, error) {
		calls++
		if calls == 1 {
			return guardrails.Verdict{}, guardrails.ErrSurface
		}
		return guardrails.WireVerdict{Action: "block"}.Verdict()
	})
	for _, tc := range []struct {
		revision, text string
		phase          guardrail.Phase
		calls          int
	}{
		{"a", "one", guardrail.Input, 1},
		{"a", "one", guardrail.Input, 2},
		{"a", "one", guardrail.Input, 2},
		{"b", "one", guardrail.Input, 3},
		{"b", "two", guardrail.Input, 4},
		{"b", "two", guardrail.Output, 5},
		{"b", "two", guardrail.Output, 6},
	} {
		got, err := run(t.Context(), guardrails.Revision{ID: tc.revision}, guardrails.ModelSpec{}, guardrails.Evaluation{Phase: tc.phase, Segments: []guardrails.Segment{{Text: tc.text}}})
		if calls != tc.calls || (err != nil) != (tc.calls == 1) || err == nil && !got.Flagged() {
			t.Fatalf("%+v calls %d verdict %+v error %v", tc, calls, got, err)
		}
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

func keywordPolicy(phase guardrail.Phase, action guardrail.Action) guardrails.Pinned {
	rule := guardrails.Revision{
		ID:            "rev",
		GuardrailID:   "guard",
		Type:          "builtin.keywords",
		Configuration: []byte(`{"words":["forbidden"]}`),
		TimeoutMS:     1000,
		OnError:       guardrail.FailClosed,
	}
	return guardrails.Pinned{
		Policy: guardrails.PolicyRevision{
			Entries: []guardrails.Entry{{GuardrailID: rule.GuardrailID, RevisionID: rule.ID, Phase: phase, Action: action}},
		},
		Definitions: map[string]guardrails.Revision{rule.ID: rule},
	}
}

func TestParallelPrecheckCoversOnlyUnchangedInput(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, engine, err := keywordPolicy(guardrail.InputParallel, guardrail.Block).Compile()
		if err != nil {
			t.Fatal(err)
		}
		g := Inspection{State: &State{Engine: engine, Input: []guardrails.Segment{{ID: "message", Text: "safe"}}}}
		log := slog.New(slog.DiscardHandler)
		if err := g.CheckParallel(t.Context(), log); err != nil {
			t.Fatal(err)
		}
		if p := g.StartParallel(t.Context(), log, func() {}); p != nil {
			p.Cancel()
			t.Fatal("duplicate evaluation")
		}
		g.Input = []guardrails.Segment{{ID: "message", Text: "forbidden"}}
		upstream, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := g.StartParallel(t.Context(), log, cancel)
		if p == nil {
			t.Fatal("changed input was not checked")
		}
		defer p.Cancel()
		if err := p.BeforeFrame(wire.Chat, []byte("data: [DONE]\n\n")); !errors.Is(err, guardrails.ErrBlocked) {
			t.Fatal(err)
		}
		if err := p.Join(false); !errors.Is(err, guardrails.ErrBlocked) {
			t.Fatal(err)
		}
		decisions := g.Evidence()
		if len(decisions) != 2 || decisions[1].Outcome != guardrail.Blocked {
			t.Fatal(decisions)
		}
		synctest.Wait()
		if upstream.Err() == nil {
			t.Fatal("upstream not cancelled")
		}
	})
}

func TestInspectionRewritesOnlyInspectableContent(t *testing.T) {
	t.Parallel()
	for _, phase := range []guardrail.Phase{guardrail.Input, guardrail.Output} {
		_, engine, err := keywordPolicy(phase, guardrail.Redact).Compile()
		if err != nil {
			t.Fatal(err)
		}
		g := Inspection{State: new(State), Family: wire.Chat}
		if e := g.Begin(t.Context(), engine, Surface{Unary: true}); e == nil {
			t.Fatal("unrewritable operation admitted")
		}
		if e := g.Begin(t.Context(), engine, Surface{}); e != nil {
			t.Fatal(e)
		}
		const raw = `{"messages":[{"role":"user","content":"prefix forbidden"}],"model":"demo"}`
		doc, err := oif.ParseJSONString(raw, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		input, err := g.InspectInput(t.Context(), doc, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		output, err := g.InspectOutput([]byte(`{"choices":[{"message":{"role":"assistant","content":"prefix forbidden"}}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if doc.Raw() != raw ||
			strings.Contains(input.Document.Raw(), "forbidden") != (phase != guardrail.Input) ||
			strings.Contains(string(output), "forbidden") != (phase != guardrail.Output) ||
			!strings.Contains(string(output), "prefix") ||
			!strings.Contains(input.Document.Raw(), "prefix") ||
			len(g.Evidence()) != 1 {
			t.Fatal(input.Document.Raw(), string(output), g.Evidence())
		}
	}
}

func TestBatchContinuesAfterBlockAndReleasesPermit(t *testing.T) {
	t.Parallel()
	gate := ingress.NewGate(nil, concurrency.NewPool(1), nil, 4096, time.Now)
	var finished int
	var decisions []guardrail.Evidence
	evaluator := Evaluator{Gate: gate, Ready: func() bool { return true }, OpenPinned: func(context.Context, Member) (Session, func(*fault.Error)) {
		return Session{
			Available: true, RequestID: func() string { return "r" }, Bind: func(e *guardrails.Engine) *guardrails.Engine { return e },
			Dispatched: func() {}, Record: func(d []guardrail.Evidence) { decisions = append(decisions, d...) },
		}, func(e *fault.Error) {
			if e != nil {
				t.Fatal(e)
			}
			finished++
		}
	}}
	item := func(text string) guardrails.PinnedApplication {
		return guardrails.PinnedApplication{
			Pinned:      keywordPolicy(guardrail.Input, guardrail.Block),
			Application: guardrails.Application{Phase: guardrail.Input, Segments: []guardrails.Segment{{ID: "text", Text: text}}},
		}
	}
	request := httptest.NewRequest("POST", "/", nil)
	results, err := evaluator.EvaluateGuardrailsBatch(request, Member{}, []guardrails.PinnedApplication{item("forbidden"), item("safe")})
	if err != nil ||
		len(results) != 2 ||
		finished != 2 ||
		len(decisions) != 2 ||
		decisions[0].Outcome != guardrail.Blocked ||
		decisions[1].Outcome == guardrail.Blocked ||
		results[1].Segments[0].Text != "safe" {
		t.Fatal(results, err, finished, decisions)
	}
	if !gate.Admit(t.Context()) {
		t.Fatal("batch retained the admission permit")
	}
	defer gate.Release(t.Context())
	if _, err := evaluator.EvaluateGuardrailsBatch(request, Member{}, nil); !errors.Is(err, fault.Overloaded) {
		t.Fatal(err)
	}
}
