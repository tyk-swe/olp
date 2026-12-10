package kernel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/plugin/abi"
)

func (s *Server) guardrailRequest(ctx context.Context, clientIP string, release *release.Release) request {
	req := s.mintedRequest(clientIP, release)
	req.trace = telemetry.LinkedRequest(ctx)
	return req
}

func (s *Server) modelGuardrail(ctx context.Context, parent *Call, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (verdict guardrails.Verdict, err error) {
	if parent.internalModel || parent.request.release == nil {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	// Candidate preparation can see identical effective input for several
	// targets. Charge one evaluator request for each distinct synchronous input.
	if e.Phase == guardrail.Input {
		raw, _ := json.Marshal(struct {
			Revision string
			Segments []guardrails.Segment
		}{d.ID, e.Segments})
		key := sha256.Sum256(raw)
		if value, ok := parent.guard.models[key]; ok {
			return value, nil
		}
		defer func() {
			if err == nil {
				if parent.guard.models == nil {
					parent.guard.models = map[[32]byte]guardrails.Verdict{}
				}
				parent.guard.models[key] = verdict
			}
		}()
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

func (s *Server) authorizeModelEvaluatorRoute(parent *Call, slug string) (routing.Route, bool) {
	// A retained serving snapshot contains only its pinned route/provider.
	// Evaluators belong to the full release pinned at request admission.
	route, ok := parent.request.release.Snapshot().FindRoute(slug)
	if !ok {
		return routing.Route{}, false
	}
	if parent.authorize != nil && parent.authorize(&route) != nil {
		return routing.Route{}, false
	}
	if parent.keyID != "" && !parent.authority.Allows("inference", route.Slug, route.ProjectID, s.Now()) {
		return routing.Route{}, false
	}
	return route, true
}

func (s *Server) newEvaluatorCall(ctx context.Context, parent *Call, d guardrails.Revision, route *routing.Route) *Call {
	origin := usage.OriginClassifier
	if parent.keyID == "" {
		origin = usage.OriginPlayground
	}
	return newCall(s.guardrailRequest(ctx, parent.request.clientIP, parent.request.release), noFamily, parent.callIdentity,
		callLineage{origin: origin, parent: parent.request.accountingID(), priority: parent.priority, evaluatorGuardrailID: d.GuardrailID, internalModel: true},
		callWork{authorize: parent.authorize, routeLeg: routeLeg{Route: route}})
}

func (s *Server) runSemanticGuardrail(ctx context.Context, parent *Call, d guardrails.Revision, route *routing.Route, similarity guardrails.SemanticRule, e guardrails.Evaluation) (guardrails.Verdict, error) {
	if !slices.Contains(route.Operations, "embeddings") {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	embeddingInputs, err := guardrails.SemanticInputs(e, similarity)
	if err != nil || len(embeddingInputs) == 0 {
		return guardrails.Verdict{}, err
	}
	x := s.newEvaluatorCall(ctx, parent, d, route)
	defer s.SettleAdmission(context.WithoutCancel(ctx), x)
	body, _ := json.Marshal(map[string]any{"model": route.Slug, "input": embeddingInputs, "encoding_format": "float"})
	x.request.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	x.family, x.mode = wire.Embeddings, "unary"
	raw, out, surfaceErr := s.executeSemanticEmbeddings(ctx, x, route, body)
	if surfaceErr != nil {
		return guardrails.Verdict{}, surfaceErr
	}
	s.Finish(x, out, max(200, errorStatus(out.Err)))
	if out.Err != nil {
		return guardrails.Verdict{}, out.Err
	}
	return guardrails.SemanticVerdict(raw, similarity, len(embeddingInputs)-len(similarity.Utterances))
}

func (s *Server) executeSemanticEmbeddings(ctx context.Context, x *Call, route *routing.Route, body []byte) ([]byte, *Outcome, error) {
	raw, out, err := s.executeEmbeddingCall(ctx, x, route, body, guardrailAuthorizer(s, x))
	if err != nil {
		return nil, nil, guardrails.ErrSurface
	}
	return raw, out, nil
}

func (s *Server) runRuleModelGuardrail(ctx context.Context, parent *Call, d guardrails.Revision, route *routing.Route, rule guardrails.ModelRule, text string) (guardrails.Verdict, error) {
	x := s.newEvaluatorCall(ctx, parent, d, route)
	defer s.SettleAdmission(context.WithoutCancel(ctx), x)
	raw, out, err := s.executeRuleEvaluator(ctx, x, route, text)
	if err != nil {
		return guardrails.Verdict{}, err
	}
	s.Finish(x, out, max(200, errorStatus(out.Err)))
	if out.Err != nil {
		return guardrails.Verdict{}, out.Err
	}
	return guardrails.ModelVerdict(raw, rule)
}

func (s *Server) executeRuleEvaluator(ctx context.Context, x *Call, route *routing.Route, text string) ([]byte, *Outcome, error) {
	if slices.Contains(route.Operations, "classification") || slices.Contains(route.Operations, "moderation") {
		dialect := "tei-classification"
		body, _ := json.Marshal(map[string]string{"inputs": text})
		if slices.Contains(route.Operations, "moderation") {
			dialect = "openai-moderation"
			body, _ = json.Marshal(map[string]string{"model": route.Slug, "input": text})
		}
		codec, _ := registry.Lookup(dialect)
		source, parseErr := unary.Parse(dialect, body, int(s.Config.MaxBodyBytes))
		if parseErr != nil {
			return nil, nil, guardrails.ErrSurface
		}
		x.unary = &unaryCall{source: source, dialect: codec, route: route.Slug, surface: codec.Surface}
		x.mode = "unary"
		if e := s.prepareUnary(ctx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		if e := s.admitClassifier(ctx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		result := s.runUnaryAttempts(ctx, x)
		return result.result.Body, &Outcome{Err: result.err, Committed: result.committed, Cancelled: result.cancelled}, nil
	}
	if !slices.Contains(route.Operations, "generation") {
		return nil, nil, guardrails.ErrSurface
	}
	body, _ := json.Marshal(map[string]any{"model": route.Slug, "messages": []map[string]string{{"role": "user", "content": text}}})
	parsed, err := protocols.Parse(wire.Chat, body, "")
	if err != nil {
		return nil, nil, err
	}
	x.family, x.generation.parsed = wire.Chat, parsed
	if e := s.prepare(ctx, x, guardrailAuthorizer(s, x)); e != nil {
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

func (s *Server) pluginGuardrail(ctx context.Context, d guardrails.Revision, spec guardrails.PluginSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
	host, ok := s.Config.Predicates.(interface {
		Guardrail(context.Context, string, abi.GuardrailRequest) (abi.GuardrailVerdict, error)
	})
	if !ok {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	in := abi.GuardrailRequest{Guardrail: d.Name, Phase: string(e.Phase), RequestID: e.RequestID, Route: e.Route, Segments: make([]abi.GuardrailSegment, len(e.Segments))}
	for i, segment := range e.Segments {
		in.Segments[i] = abi.GuardrailSegment{ID: segment.ID, Role: string(segment.Role), Text: segment.Text, Kind: string(segment.Kind), ToolName: segment.ToolName, Untrusted: segment.Untrusted}
	}
	verdict, err := host.Guardrail(ctx, spec.Version, in)
	if err != nil {
		return guardrails.Verdict{}, guardrails.ErrSurface
	}
	out := guardrails.WireVerdict{Action: verdict.Action, Categories: verdict.Categories, Redactions: make([]guardrails.Redaction, len(verdict.Redactions))}
	for i, r := range verdict.Redactions {
		out.Redactions[i] = guardrails.Redaction{Segment: r.Segment, Start: r.Start, End: r.End, Replacement: r.Replacement}
	}
	return out.Verdict()
}
