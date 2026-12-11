package kernel

import (
	"context"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) boundGuardrails(x *Call, engine *guardrails.Engine) *guardrails.Engine {
	if engine == nil {
		return nil
	}
	return s.guards.Bind(&x.guard, engine, x.request.release,
		func(ctx context.Context, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
			return s.modelGuardrail(ctx, x, d, spec, e)
		})
}

func (s *Server) bindGuardrails(ctx context.Context, x *Call) *fault.Error {
	engine := s.boundGuardrails(x, x.Snapshot().GuardrailEngine(x.Route.Slug, x.keyID))
	if engine == nil {
		x.guard.Engine = nil
		return nil
	}
	// Retained content is read directly from the provider, outside this
	// request's output inspection and masking lifetime.
	retainsOutput := x.providerState && (refs.StoreRequested(x.generation.parsed) || refs.BackgroundRequested(x.generation.parsed))
	opaqueInput := false
	if x.generation.resources != nil {
		for _, resource := range x.generation.resources.bound {
			if resource == nil {
				continue
			}
			if resource.Kind == "conversation" {
				retainsOutput = true
			}
			// Prior Responses retain their existing continuation contract.
			// Newly supplied provider resources have no content inspection path.
			if resource.Kind != resources.KindResponse && resource.Kind != resources.KindStrictResponse {
				opaqueInput = true
			}
		}
	}
	return x.inspection().Begin(ctx, engine, guardeval.Surface{
		Unary: x.unary != nil, RetainsOutput: retainsOutput, OpaqueInput: opaqueInput,
		Request: x.generation.parsed, Window: x.Snapshot().GuardrailWindow(),
	})
}

func (x *Call) inspection() guardeval.Inspection {
	return guardeval.Inspection{
		State: &x.guard, RequestID: x.request.accountingID(), Route: x.Route.Slug,
		Family: x.family, InternalModel: x.internalModel, Streaming: x.generation.parsed != nil && x.generation.parsed.Stream,
	}
}

func (x *Call) evaluateGuardrailInput(ctx context.Context, document oif.Document, recoverable bool) (guardeval.Input, error) {
	recovery := recoverable && x.workflow != nil
	input, err := x.inspection().InspectInput(ctx, document, recovery, x.workflowRecovery.Calls)
	if recovery && len(input.Recovery) > 0 {
		x.workflowRecovery.Segments = input.Recovery
	}
	return input, err
}

func (s *Server) startParallel(ctx context.Context, x *Call, cancelUpstream context.CancelFunc) *guardeval.Parallel {
	if !x.guard.Engine.HasPhase(guardrail.InputParallel) || x.cache.CheckedParallel(x.guard.Engine, x.guard.Input) {
		return nil
	}
	return x.inspection().StartParallel(ctx, s.Log, cancelUpstream)
}

func (x *Call) guardrailHeaders(h http.Header, streamed, trailers bool) {
	if x.guard.Engine == nil {
		return
	}
	if !x.request.guardrailMetadata && !x.responseMetadata {
		return
	}
	if streamed && !trailers {
		h.Add("Trailer", "X-OLP-Guardrails")
	}
	decisions := x.guard.Evidence()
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

func (x *Call) GuardrailSurfaceGate(route *routing.Route) *fault.Error {
	if engine := x.Snapshot().GuardrailEngine(route.Slug, x.keyID); engine != nil {
		x.guard.Engine = engine
		result, err := engine.Unavailable()
		x.guard.Record(result.Decisions)
		if err != nil {
			return fault.Guardrail(err)
		}
	}
	return nil
}

func guardrailAuthorizer(s *Server, x *Call) func(*routing.Route) *fault.Error {
	if x.authorize != nil {
		return x.authorize
	}
	return s.keyAuthorizer(x.authority)
}
