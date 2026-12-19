package guardeval

import (
	"context"
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/guardrails"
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
