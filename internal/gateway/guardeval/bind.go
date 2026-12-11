package guardeval

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/external"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/plugin/abi"
)

var errGuardrailCredentials = errors.New("guardrail credentials unavailable")

type PluginHost interface {
	Guardrail(context.Context, string, abi.GuardrailRequest) (abi.GuardrailVerdict, error)
}

type Model func(context.Context, guardrails.Revision, guardrails.ModelSpec, guardrails.Evaluation) (guardrails.Verdict, error)

type Binder struct {
	evaluator func(guardrails.Caller) guardrails.Evaluator
	plugins   PluginHost
}

func NewBinder(policy *egress.Policy, plugins PluginHost, evaluator func(guardrails.Caller) guardrails.Evaluator) *Binder {
	if evaluator != nil {
		return &Binder{evaluator: evaluator, plugins: plugins}
	}
	runner := &external.Runner{Egress: *policy, Clients: egress.NewConnectionClientCache(128)}
	return &Binder{evaluator: runner.For, plugins: plugins}
}

func (b *Binder) Bind(state *State, engine *guardrails.Engine, rel *release.Release, run Model) *guardrails.Engine {
	if engine == nil {
		return nil
	}
	return engine.Bind(b.evaluator(guardrails.Caller{
		Credential: func(_ context.Context, id string) ([]byte, error) {
			if rel == nil {
				return nil, errGuardrailCredentials
			}
			secret, ok := rel.Credential(id)
			if !ok {
				return nil, errGuardrailCredentials
			}
			return secret, nil
		},
		Model:  state.model(run),
		Plugin: b.plugin,
	})).ObservedBy(Observe)
}

func (s *State) model(run Model) Model {
	return func(ctx context.Context, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (verdict guardrails.Verdict, err error) {
		// Candidate preparation can see identical effective input for several
		// targets. Charge one evaluator request for each distinct synchronous input.
		if e.Phase == guardrail.Input {
			raw, _ := json.Marshal(struct {
				Revision string
				Segments []guardrails.Segment
			}{d.ID, e.Segments})
			key := sha256.Sum256(raw)
			if value, ok := s.models[key]; ok {
				return value, nil
			}
			defer func() {
				if err == nil {
					if s.models == nil {
						s.models = map[[32]byte]guardrails.Verdict{}
					}
					s.models[key] = verdict
				}
			}()
		}
		return run(ctx, d, spec, e)
	}
}

func (b *Binder) plugin(ctx context.Context, d guardrails.Revision, spec guardrails.PluginSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
	if b.plugins == nil {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	in := abi.GuardrailRequest{Guardrail: d.Name, Phase: string(e.Phase), RequestID: e.RequestID, Route: e.Route, Segments: make([]abi.GuardrailSegment, len(e.Segments))}
	for i, segment := range e.Segments {
		in.Segments[i] = abi.GuardrailSegment{ID: segment.ID, Role: string(segment.Role), Text: segment.Text, Kind: string(segment.Kind), ToolName: segment.ToolName, Untrusted: segment.Untrusted}
	}
	verdict, err := b.plugins.Guardrail(ctx, spec.Version, in)
	if err != nil {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	out := guardrails.WireVerdict{Action: verdict.Action, Categories: verdict.Categories, Redactions: make([]guardrails.Redaction, len(verdict.Redactions))}
	for i, r := range verdict.Redactions {
		out.Redactions[i] = guardrails.Redaction{Segment: r.Segment, Start: r.Start, End: r.End, Replacement: r.Replacement}
	}
	return out.Verdict()
}
