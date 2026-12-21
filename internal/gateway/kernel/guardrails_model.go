package kernel

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Inference) guardrailRequest(ctx context.Context, clientIP string, release *release.Release) incoming {
	req := s.core.entry.mintedRequest(clientIP, release)
	req.base.trace = telemetry.LinkedRequest(ctx)
	return req
}

func (s *Inference) modelGuardrail(ctx context.Context, parent *Run, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
	if parent.lineage.internalModel || parent.Identity.release == nil {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	route, ok := s.authorizeModelEvaluatorRoute(parent, spec.Route)
	if !ok {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	similarity, semantic := spec.Judge.(guardrails.SemanticRule)
	rule, _ := spec.Judge.(guardrails.ModelRule)
	if semantic {
		return s.runSemanticGuardrail(ctx, parent, d, &route, similarity, e)
	}
	segments, _ := json.Marshal(e.Segments)
	text := rule.Prompt + "\n" + string(segments)
	return s.runRuleModelGuardrail(ctx, parent, d, &route, rule, text)
}

func (s *Inference) authorizeModelEvaluatorRoute(parent *Run, slug string) (routing.Route, bool) {
	// A retained serving snapshot contains only its pinned route/provider.
	// Evaluators belong to the full release pinned at request admission.
	route, ok := parent.Identity.release.Snapshot().FindRoute(slug)
	if !ok {
		return routing.Route{}, false
	}
	if parent.Plan.authorize != nil && parent.Plan.authorize(&route) != nil {
		return routing.Route{}, false
	}
	if parent.Caller.keyID != "" && !parent.Caller.authority.Allows("inference", route.Slug, route.ProjectID, s.Now()) {
		return routing.Route{}, false
	}
	return route, true
}

func (s *Inference) newEvaluatorCall(ctx context.Context, parent *Run, d guardrails.Revision, route *routing.Route, family wire.Format, dialect string) *Run {
	origin := usage.OriginClassifier
	if parent.Caller.keyID == "" {
		origin = usage.OriginPlayground
	}
	work := initialPlan{plan: RoutePlan{authorize: parent.Plan.authorize, Leg: RouteLeg{Route: route}}, mode: "unary"}
	if dialect != "" {
		codec, _ := registry.Lookup(dialect)
		work.operation, work.surface = codec.Operation.ID, codec.Surface
	}
	return newRun(s.guardrailRequest(ctx, parent.Identity.clientIP, parent.Identity.release), family, parent.Caller,
		lineage{origin: origin, parent: parent.Identity.accountingID(), priority: parent.lineage.priority, evaluatorGuardrailID: d.GuardrailID, internalModel: true},
		work)
}

func (s *Inference) runSemanticGuardrail(ctx context.Context, parent *Run, d guardrails.Revision, route *routing.Route, similarity guardrails.SemanticRule, e guardrails.Evaluation) (guardrails.Verdict, error) {
	if !slices.Contains(route.Operations, "embeddings") {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	embeddingInputs, err := guardrails.SemanticInputs(e, similarity)
	if err != nil || len(embeddingInputs) == 0 {
		return guardrails.Verdict{}, err
	}
	x := s.newEvaluatorCall(ctx, parent, d, route, wire.Embeddings, "")
	defer s.core.settle.SettleAdmission(context.WithoutCancel(ctx), x)
	body, _ := json.Marshal(map[string]any{"model": route.Slug, "input": embeddingInputs, "encoding_format": "float"})
	x.Input.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	raw, out, surfaceErr := s.executeSemanticEmbeddings(ctx, x, route, body)
	if surfaceErr != nil {
		return guardrails.Verdict{}, surfaceErr
	}
	s.core.settle.Finish(x, out, max(200, errorStatus(out.Err)))
	if out.Err != nil {
		return guardrails.Verdict{}, out.Err
	}
	return guardrails.SemanticVerdict(raw, similarity, len(embeddingInputs)-len(similarity.Utterances))
}

func (s *Inference) executeSemanticEmbeddings(ctx context.Context, x *Run, route *routing.Route, body []byte) ([]byte, *Outcome, error) {
	raw, out, err := s.executeEmbeddingCall(ctx, x, route, body, guardrailAuthorizer(s.core.plan, x))
	if err != nil {
		return nil, nil, guardrails.ErrSurface
	}
	return raw, out, nil
}

func (s *Inference) runRuleModelGuardrail(ctx context.Context, parent *Run, d guardrails.Revision, route *routing.Route, rule guardrails.ModelRule, text string) (guardrails.Verdict, error) {
	family, dialect := wire.Chat, ""
	if slices.Contains(route.Operations, "moderation") {
		family, dialect = noFamily, "openai-moderation"
	} else if slices.Contains(route.Operations, "classification") {
		family, dialect = noFamily, "tei-classification"
	}
	x := s.newEvaluatorCall(ctx, parent, d, route, family, dialect)
	defer s.core.settle.SettleAdmission(context.WithoutCancel(ctx), x)
	raw, out, err := s.executeRuleEvaluator(ctx, x, route, text, dialect)
	if err != nil {
		return guardrails.Verdict{}, err
	}
	s.core.settle.Finish(x, out, max(200, errorStatus(out.Err)))
	if out.Err != nil {
		return guardrails.Verdict{}, out.Err
	}
	return guardrails.ModelVerdict(raw, rule)
}

func (s *Inference) executeRuleEvaluator(ctx context.Context, x *Run, route *routing.Route, text, dialect string) ([]byte, *Outcome, error) {
	if dialect != "" {
		body, _ := json.Marshal(map[string]string{"inputs": text})
		if dialect == "openai-moderation" {
			body, _ = json.Marshal(map[string]string{"model": route.Slug, "input": text})
		}
		codec, _ := registry.Lookup(dialect)
		source, parseErr := unary.Parse(dialect, body, int(s.Config.MaxBodyBytes))
		if parseErr != nil {
			return nil, nil, guardrails.ErrSurface
		}
		x.model.unary = &unaryCall{source: source, dialect: codec, route: route.Slug}
		x.Input.mode = "unary"
		if e := s.core.plan.prepareUnary(ctx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		if e := s.admitClassifier(ctx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		result := s.core.executor.runUnaryAttempts(ctx, x)
		return result.Result.Body, &Outcome{Err: result.Err, Committed: result.Committed, Cancelled: result.Cancelled}, nil
	}
	if !slices.Contains(route.Operations, "generation") {
		return nil, nil, guardrails.ErrSurface
	}
	body, _ := json.Marshal(map[string]any{"model": route.Slug, "messages": []map[string]string{{"role": "user", "content": text}}})
	parsed, err := protocols.Parse(wire.Chat, body, "")
	if err != nil {
		return nil, nil, err
	}
	x.model.generation.parsed = parsed
	if e := s.core.plan.prepareInference(ctx, x, guardrailAuthorizer(s.core.plan, x)); e != nil {
		return nil, &Outcome{Err: e}, nil
	}
	if e := s.admitClassifier(ctx, x); e != nil {
		return nil, &Outcome{Err: e}, nil
	}
	out := s.execute(ctx, x)
	if out.Completion != nil {
		return []byte(strings.TrimSpace(out.Completion.OutputText)), out, nil
	}
	return nil, out, nil
}
