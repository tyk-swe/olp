package kernel

import (
	"context"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Inference) boundGuardrails(x *Run, engine *guardrails.Engine) *guardrails.Engine {
	if engine == nil {
		return nil
	}
	return s.guards.Bind(&x.Accounting.guard, engine, x.Identity.release,
		func(ctx context.Context, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
			return s.modelGuardrail(ctx, x, d, spec, e)
		})
}

func (s *Inference) bindGuardrails(ctx context.Context, x *Run) *fault.Error {
	engine := s.boundGuardrails(x, x.Snapshot().GuardrailEngine(x.Plan.Leg.Route.Slug, x.Caller.keyID))
	if engine == nil {
		x.Accounting.guard.Engine = nil
		return nil
	}
	// Retained content is read directly from the provider, outside this
	// request's output inspection and masking lifetime.
	retainsOutput := x.Bindings.providerState && (refs.StoreRequested(x.model.generation.parsed) || refs.BackgroundRequested(x.model.generation.parsed))
	opaqueInput := x.model.generation.parsed != nil && protocols.HasReplayEnvelope(x.model.requestDocument(), x.Identity.family)
	if x.model.generation.resources != nil {
		retainsOutput = retainsOutput || x.model.generation.resources.Conversation
		opaqueInput = opaqueInput || x.model.generation.resources.OpaqueInput
	}
	return x.inspection().Begin(ctx, engine, guardeval.Surface{
		Unary: x.model.unary != nil, RetainsOutput: retainsOutput, OpaqueInput: opaqueInput,
		Request: x.model.generation.parsed, Window: x.Snapshot().GuardrailWindow(),
	})
}

func (x *Run) inspection() guardeval.Inspection {
	var slug string
	if x.Plan.Leg.Route != nil {
		slug = x.Plan.Leg.Route.Slug
	}
	return guardeval.Inspection{
		State: &x.Accounting.guard, RequestID: x.Identity.accountingID(), Route: slug,
		Family: x.Identity.family, InternalModel: x.lineage.internalModel, Streaming: x.model.generation.parsed != nil && x.model.generation.parsed.Stream,
	}
}

func (x *modelInput) evaluateGuardrailInput(ctx context.Context, inspection guardeval.Inspection, document oif.Document, recoverable bool) (guardeval.Input, error) {
	recovery := recoverable && x.workflow != nil
	input, err := inspection.InspectInput(ctx, document, recovery, x.workflowRecovery.Calls)
	if recovery && len(input.Recovery) > 0 {
		x.workflowRecovery.Segments = input.Recovery
	}
	return input, err
}

func (s *Executor) startParallel(ctx context.Context, x *Run, cancelUpstream context.CancelFunc) *guardeval.Parallel {
	if !x.Accounting.guard.Engine.HasPhase(guardrail.InputParallel) || x.Accounting.cache.CheckedParallel(x.Accounting.guard.Engine, x.Accounting.guard.Input) {
		return nil
	}
	return x.inspection().StartParallel(ctx, s.Log, cancelUpstream)
}

func (x *Run) guardrailHeaders(h http.Header, streamed, trailers bool) {
	if x.Accounting.guard.Engine == nil {
		return
	}
	if !x.Identity.guardrailMetadata && !x.Accounting.responseMetadata {
		return
	}
	if streamed && !trailers {
		h.Add("Trailer", "X-OLP-Guardrails")
	}
	decisions := x.Accounting.guard.Evidence()
	values := []string{}
	for _, d := range decisions {
		if d.Outcome != guardrail.Passed && d.Outcome != guardrail.Skipped {
			values = append(values, d.GuardrailID+"@"+d.Revision+":"+string(d.Outcome))
		}
	}
	if len(values) > 0 {
		value := strings.Join(values, ",")
		if len(value) > 8192 {
			for len(values) > 0 && len(strings.Join(values, ",")) > 8192 {
				values = values[:len(values)-1]
			}
			value = strings.Join(values, ",")
		}
		h.Set("X-OLP-Guardrails", value)
	}
}

func (x *Run) GuardrailSurfaceGate(route *routing.Route) *fault.Error {
	if engine := x.Snapshot().GuardrailEngine(route.Slug, x.Caller.keyID); engine != nil {
		x.Accounting.guard.Engine = engine
		result, err := engine.Unavailable()
		x.Accounting.guard.Record(result.Decisions)
		if err != nil {
			return fault.Guardrail(err)
		}
	}
	return nil
}

func guardrailAuthorizer(s *Planner, x *Run) func(*routing.Route) *fault.Error {
	if x.Plan.authorize != nil {
		return x.Plan.authorize
	}
	return s.keyAuthorizer(x.Caller.authority)
}
