package guardrails

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

func concurrentTestEngine(phase guardrail.Phase, run EvaluatorFunc, actions ...guardrail.Action) *Engine {
	engine := &Engine{}
	for i, action := range actions {
		id := strconv.Itoa(i)
		d := Revision{ID: id, GuardrailID: id, TimeoutMS: 2000, OnError: guardrail.FailClosed}
		engine.entries = append(engine.entries, compiledEntry{
			entry: Entry{Phase: phase, Action: action}, definition: d,
			detector: externalDetector{definition: d, evaluator: run},
		})
	}
	return engine
}

func TestIndependentExternalChecks(t *testing.T) {
	t.Parallel()
	for _, phase := range []guardrail.Phase{guardrail.Input, guardrail.InputParallel, guardrail.Output, guardrail.OutputAsync, guardrail.OutputStream} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			ready := make(chan struct{})
			var calls atomic.Int32
			var observed []string
			actions := make([]guardrail.Action, maxConcurrentDetectors+1)
			for i := range actions {
				actions[i] = guardrail.Annotate
			}
			var completed atomic.Int32
			e := concurrentTestEngine(phase, func(ctx context.Context, d Revision, _ Spec, request Evaluation) (Verdict, error) {
				if request.Phase != phase || request.Segments[0].Text != "hello" {
					t.Errorf("wrong input %+v", request)
				}
				if d.ID != strconv.Itoa(maxConcurrentDetectors) {
					request.Segments[0].Text = "isolated"
				}
				count := calls.Add(1)
				if count == maxConcurrentDetectors {
					close(ready)
				}
				if count > maxConcurrentDetectors && completed.Load() < maxConcurrentDetectors {
					t.Error("concurrency bound exceeded")
				}
				select {
				case <-ready:
				case <-ctx.Done():
					t.Errorf("checks did not overlap: %v", ctx.Err())
				}
				completed.Add(1)
				return Flag("match"), nil
			}, actions...).ObservedBy(func(context.Context) func(guardrail.Evidence, int64) {
				return func(ev guardrail.Evidence, _ int64) { observed = append(observed, ev.Revision) }
			})
			input := Evaluation{Phase: phase, Segments: []Segment{{ID: "s", Text: "hello"}}}
			evaluate := e.Evaluate
			if phase == guardrail.OutputStream {
				evaluate = e.EvaluatePostStream
			}
			out, err := evaluate(t.Context(), input, nil)
			if err != nil || len(out.Decisions) != len(actions) || len(observed) != len(actions) {
				t.Fatalf("got %+v %v", out, err)
			}
			for i, ev := range out.Decisions {
				if observed[i] != strconv.Itoa(i) || ev.Revision != observed[i] || ev.Outcome != guardrail.Annotated {
					t.Fatalf("decision %d: %+v, observers %v", i, ev, observed)
				}
			}
		})
	}
}

func TestExternalChecksRespectBlockAndTransformOrder(t *testing.T) {
	t.Parallel()
	for _, failClosed := range []bool{false, true} {
		var later atomic.Bool
		e := concurrentTestEngine(guardrail.Output, func(ctx context.Context, d Revision, _ Spec, request Evaluation) (Verdict, error) {
			switch d.ID {
			case "0":
				return redacting([]Redaction{{Segment: "text", Start: 0, End: 6, Replacement: "public"}}, "match"), nil
			case "1", "2":
				if request.Segments[0].Text != "public" {
					t.Error("unredacted data reached a later external check")
				}
				if d.ID == "2" && failClosed {
					<-ctx.Done()
					return Verdict{}, ctx.Err()
				}
				return Flag("match"), nil
			default:
				later.Store(true)
				return Verdict{}, nil
			}
		}, guardrail.Redact, guardrail.Annotate, guardrail.Block, guardrail.Annotate)
		e.entries[2].definition.TimeoutMS = 50
		result, err := evaluateText(t, e, "secret", guardrail.Output, nil)
		want := guardrail.Blocked
		if failClosed {
			want = guardrail.FailedClosed
		}
		if !errors.Is(err, ErrBlocked) || later.Load() || len(result.Decisions) != 3 || result.Decisions[2].Outcome != want || !result.Changed || result.Segments[0].Text != "public" {
			t.Fatalf("later=%v result=%+v err=%v", later.Load(), result, err)
		}
	}
}
