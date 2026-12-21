package kernel

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	// classifierText bounds the request text a classifier predicate sends.
	classifierText = 32 << 10
	// pluginPredicateTimeout bounds one plugin predicate call.
	pluginPredicateTimeout = 250 * time.Millisecond
)

// Outcomes of a classifier or plugin predicate that could not decide. Either
// way the selector does not match and the next one is evaluated.
const (
	classifierFailed    = "classifier_failed"
	classifierForbidden = "classifier_forbidden"
	pluginFailed        = "plugin_failed"
)

// classification is a classifier route's answer to one request.
type classification struct {
	label   string
	score   *float64
	failure string
}

// RoutePredicates runs the route_predicate hooks of confined plugins.
type RoutePredicates interface {
	RoutePredicate(ctx context.Context, digest string, input abi.RoutePredicate) (bool, error)
}

// evaluator answers the dynamic predicates of a request's route selectors,
// over the features the selectors already see. A classifier is asked before a
// plugin, and both must match.
func (s *Inference) evaluator(ctx context.Context, x *Run, features *routing.Features) func(routing.Selector) routing.PredicateResult {
	return func(selector routing.Selector) routing.PredicateResult {
		var result routing.PredicateResult
		if c := selector.When.Classifier; c != nil {
			answer := s.classify(ctx, x, c)
			if answer.failure != "" {
				return routing.PredicateResult{Failure: answer.failure}
			}
			result = routing.PredicateResult{Matched: c.Accepts(answer.label, answer.score), Label: answer.label}
			if !result.Matched {
				return result
			}
		}
		if p := selector.When.Plugin; p != nil {
			verdict := s.pluginPredicate(ctx, x.Plan.Leg.Route.Slug, selector.ID, p, features)
			verdict.Label = result.Label
			return verdict
		}
		return result
	}
}

func (s *Inference) pluginPredicate(ctx context.Context, route, selector string, p *routing.PluginPredicate, features *routing.Features) routing.PredicateResult {
	if s.Config.Predicates == nil || features == nil {
		return routing.PredicateResult{Failure: pluginFailed}
	}
	ctx, cancel := context.WithTimeout(ctx, pluginPredicateTimeout)
	defer cancel()
	match, err := s.Config.Predicates.RoutePredicate(ctx, p.Digest, abi.RoutePredicate{
		Route: route, Selector: selector, Operation: features.Operation,
		InputTokens: features.InputTokens, OutputTokens: features.OutputTokens,
		Streaming: features.Streaming, Tools: features.Tools, Modalities: features.Modalities,
		StructuredOutput: features.StructuredOutput, ReasoningEffort: features.ReasoningEffort,
	})
	if err != nil {
		return routing.PredicateResult{Failure: pluginFailed}
	}
	return routing.PredicateResult{Matched: match}
}

// classify asks a classifier route about the caller's request, once per
// route and request however many selectors consult it.
func (s *Inference) classify(ctx context.Context, x *Run, c *routing.ClassifierPredicate) classification {
	if answer, ok := x.Plan.Budget.classified[c.Route]; ok {
		return answer
	}
	answer := s.callClassifier(ctx, x, c)
	if x.Plan.Budget.classified == nil {
		x.Plan.Budget.classified = map[string]classification{}
	}
	x.Plan.Budget.classified[c.Route] = answer
	return answer
}

// callClassifier sends the text of the caller's last user turn to the
// classifier route as a request of its own: accounted to the caller's key
// with the classifier origin and its own key reservation, bounded by the
// predicate's deadline. The caller is still being planned and has no lease. A
// classification route answers with its highest-scoring label, a generation
// route with its trimmed reply.
func (s *Inference) callClassifier(ctx context.Context, parent *Run, c *routing.ClassifierPredicate) classification {
	route, ok := parent.Snapshot().FindRoute(c.Route)
	switch {
	case !ok || parent.model.generation.parsed == nil:
		return classification{failure: classifierFailed}
	case parent.Plan.authorize != nil && parent.Plan.authorize(&route) != nil:
		return classification{failure: classifierForbidden}
	}
	text := protocols.RequestText(parent.model.generation.parsed, classifierText)
	if text == "" {
		return classification{failure: classifierFailed}
	}
	timeout := time.Duration(min(c.TimeoutMS, route.OverallTimeout)) * time.Millisecond
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	family := wire.Chat
	work := initialPlan{pricing: parent.Pricing, plan: RoutePlan{Leg: RouteLeg{affinity: []byte(parent.Caller.keyID), Route: &route}}}
	if slices.Contains(route.Operations, "classification") {
		family = noFamily
		work.operation, work.surface = "classification", "native"
	}
	x := newRun(s.core.entry.mintedRequest(parent.Identity.clientIP, parent.Identity.release), family, parent.Caller,
		lineage{origin: usage.OriginClassifier, parent: parent.Identity.accountingID(), priority: parent.lineage.priority},
		work)
	defer s.core.settle.SettleAdmission(ctx, x)
	var answer classification
	var out *Outcome
	if slices.Contains(route.Operations, "classification") {
		answer, out = s.predict(ctx, x, route.Slug, text)
	} else {
		answer, out = s.generateLabel(ctx, x, route.Slug, text)
	}
	s.core.settle.Finish(x, out, cmp.Or(errorStatus(out.Err), 200))
	return answer
}

// prediction is one label of a TEI classification result.
type prediction struct {
	Label string  `json:"label"`
	Score float64 `json:"score"`
}

// predict asks a strict classification route, in the TEI dialect, for the
// labels of the text.
func (s *Inference) predict(ctx context.Context, x *Run, slug, text string) (classification, *Outcome) {
	failed := classification{failure: classifierFailed}
	codec, _ := registry.Lookup("tei-classification")
	body, _ := json.Marshal(map[string]string{"inputs": text})
	if x.Snapshot().HasBodyLimits() {
		x.Input.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	}
	x.model.unary = &unaryCall{dialect: codec, route: slug}
	x.Input.mode = "unary"
	source, err := unary.Parse(codec.Identity.ID, body, int(s.Config.MaxBodyBytes))
	if err != nil {
		return failed, &Outcome{Err: fault.Request(err)}
	}
	x.model.unary.source = source
	if e := s.core.plan.prepareUnary(ctx, x); e != nil {
		return failed, &Outcome{Err: e}
	}
	if e := s.admitClassifier(ctx, x); e != nil {
		return failed, &Outcome{Err: e}
	}
	result := s.core.executor.runUnaryAttempts(ctx, x)
	if result.Err != nil {
		return failed, &Outcome{Err: result.Err, Committed: result.Committed, Cancelled: result.Cancelled}
	}
	x.Accounting.facts[len(x.Accounting.facts)-1].Committed = true
	var predictions []prediction
	if json.Unmarshal(result.Result.Body, &predictions) != nil || len(predictions) == 0 {
		return failed, &Outcome{Committed: true}
	}
	top := slices.MaxFunc(predictions, func(a, b prediction) int { return cmp.Compare(a.Score, b.Score) })
	return classification{label: top.Label, score: &top.Score}, &Outcome{Committed: true}
}

// generateLabel asks a generation route for a reply to the text and takes the
// reply as the label.
func (s *Inference) generateLabel(ctx context.Context, x *Run, slug, text string) (classification, *Outcome) {
	failed := classification{failure: classifierFailed}
	body, _ := json.Marshal(map[string]any{"model": slug, "messages": []map[string]string{{"role": "user", "content": text}}})
	if x.Snapshot().HasBodyLimits() {
		x.Input.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	}
	parsed, err := protocols.Parse(wire.Chat, body, "")
	if err != nil {
		return failed, &Outcome{Err: fault.Request(err)}
	}
	x.model.generation.parsed = parsed
	if e := s.core.plan.prepareInference(ctx, x, s.core.plan.keyAuthorizer(x.Caller.authority)); e != nil {
		return failed, &Outcome{Err: e}
	}
	if e := s.admitClassifier(ctx, x); e != nil {
		return failed, &Outcome{Err: e}
	}
	out := s.execute(ctx, x)
	if out.Err != nil || out.Completion == nil {
		return failed, out
	}
	out.Committed = true
	x.Accounting.facts[len(x.Accounting.facts)-1].Committed = true
	label := strings.TrimSpace(out.Completion.OutputText)
	if label == "" {
		return failed, out
	}
	return classification{label: label}, out
}

// admitClassifier budgets the classifier independently of its caller, which
// cannot finish planning until the label is known. It shares the caller's
// admission permit, awaiting it before any upstream work.
// Keyless evaluations share the installation, organization and project budgets.
func (s *Inference) admitClassifier(ctx context.Context, x *Run) *fault.Error {
	if e := s.Gate.AwaitAdmission(ctx, x.lineage.priority); e != nil {
		return e
	}
	x.Input.estimate = requestEstimate(x)
	if x.Caller.keyID == "" {
		return s.core.entry.reserveSystemBudgets(ctx, x)
	}
	ttl := time.Duration(x.Plan.named().OverallTimeout) * time.Millisecond
	var e *fault.Error
	admitted := x.admissionLimits(x.Caller.authority)
	x.Accounting.lease, e = s.Admission.ReserveKey(ctx, admitted, x.keyRequest(quota.KeyReservationEstimate(x.Input.estimate, s.core.plan.dispatchableAttempts(x)), ttl, s.core.plan.costReservation(x, admitted)))
	return e
}

func (s *Inference) executeEmbeddingCall(ctx context.Context, x *Run, route *routing.Route, body []byte, authorize func(*routing.Route) *fault.Error) ([]byte, *Outcome, error) {
	if route.Fidelity.Strict() {
		codec, _ := registry.Lookup("openai-embeddings")
		source, err := unary.Parse("openai-embeddings", body, int(s.Config.MaxBodyBytes))
		if err != nil {
			return nil, nil, err
		}
		x.model.unary = &unaryCall{source: source, dialect: codec, route: route.Slug}
		if e := s.core.plan.prepareUnary(ctx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		embeddingCtx, cancel := x.RouteContext(ctx)
		defer cancel()
		if e := s.admitClassifier(embeddingCtx, x); e != nil {
			return nil, &Outcome{Err: e}, nil
		}
		result := s.core.executor.runUnaryAttempts(embeddingCtx, x)
		return result.Result.Body, &Outcome{Err: result.Err, Committed: result.Committed, Cancelled: result.Cancelled}, nil
	}
	parsed, err := protocols.Parse(wire.Embeddings, body, "")
	if err != nil {
		return nil, nil, err
	}
	x.model.generation.parsed = parsed
	if e := s.core.plan.prepareInference(ctx, x, authorize); e != nil {
		return nil, &Outcome{Err: e}, nil
	}
	if e := s.admitClassifier(ctx, x); e != nil {
		return nil, &Outcome{Err: e}, nil
	}
	out := s.execute(ctx, x)
	if out.Completion != nil {
		return out.Completion.Body, out, nil
	}
	return nil, out, nil
}
