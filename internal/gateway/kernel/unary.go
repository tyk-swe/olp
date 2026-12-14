package kernel

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/routing"
)

type unaryCall struct {
	source  oif.Request
	dialect operations.Dialect
	route   string
}

func (u *unaryCall) selectorDemand() *routing.TokenDemand {
	if u == nil || u.dialect.Operation.ID != wire.Embeddings.Operation() || u.dialect.Estimate == nil {
		return nil
	}
	view, err := u.dialect.Request(u.source)
	if err != nil {
		return nil
	}
	return &routing.TokenDemand{EstimatedInputTokens: u.dialect.Estimate(view)}
}

func (s *Executor) runUnaryAttempts(ctx context.Context, x *Run) AttemptOutcome[unary.Result] {
	return RunAttempts(ctx, s, x, AttemptAdapter[unary.Result]{Demand: x.attemptDemand, Dispatch: func(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, unary.Result, *AttemptFailure) {
		return s.unaryAttempt(ctx, x, attempt, provider, slot, fact)
	}})
}

func (x *Run) OperationName() string {
	if x.Bindings.retainedOperation != "" {
		return x.Bindings.retainedOperation
	}
	return x.Identity.operation
}
func (x *Identity) surfaceName() string   { return x.surface }
func (x *Identity) clientSurface() string { return x.ingress }

func (s *Inference) selectUnary(x *Run, family wire.Format, dialect string, body []byte, pathModel, routeHeader string) (bool, error) {
	explicit := dialect != ""
	if !explicit {
		ids := map[wire.Format]string{wire.Decisions: "openai-decisions", wire.GeminiDecisions: wire.Dialect(wire.GeminiDecisions), wire.SystemOne: "systemone", wire.Embeddings: "openai-embeddings", wire.Rerank: "rerank", wire.Moderation: "openai-moderation", wire.OCR: "mistral-ocr", wire.Search: "perplexity-search", wire.InputTokens: "openai-input-tokens", wire.AnthropicCount: "anthropic-count-tokens", wire.GeminiCount: "gemini-count-tokens", wire.GeminiEmbeddings: "gemini-embeddings", wire.GeminiEmbeddingsBatch: "gemini-batch-embeddings", wire.BedrockCount: "bedrock-count-tokens"}
		dialect = ids[family]
		if dialect == "" {
			return false, nil
		}
	}
	model := pathModel
	if family == wire.Search && !explicit {
		// Perplexity Search has no model field; the route arrives by header.
		if routeHeader == "" {
			return true, fault.InvalidRequest("missing_required_parameter", "X-OLP-Route must name a search route.", nil)
		}
		model = routeHeader
	}
	if model == "" {
		var header struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &header)
		model = header.Model
	}
	route, exists := x.Identity.release.Snapshot().FindRoute(model)
	// The native Gemini embedding methods exist only on strict routes, and the
	// parser that takes any other request cannot read their bodies, so an
	// unknown or transformed route is refused here with its own error.
	nativeOnly := family == wire.GeminiEmbeddings || family == wire.GeminiEmbeddingsBatch
	serving := registry.PolicyFor(family.Operation()).TransformedUnary
	if !explicit && !nativeOnly && !serving && (!exists || !route.Fidelity.Strict()) {
		return false, nil
	}
	if !exists {
		return true, fault.ModelNotFound(model)
	}
	x.Plan.Leg.Route = &route
	if !x.Plan.Strict() && !serving {
		return true, operations.Error("target_capability", "/route", "strict_native_operation", "Registered native operation endpoints require a strict route.")
	}
	codec, ok := registry.Lookup(dialect)
	if !ok {
		return true, operations.Error("target_capability", "/dialect", "registered_dialect", "The native dialect is not registered.")
	}
	x.model.unary = &unaryCall{dialect: codec, route: model}
	x.Input.mode = "unary"
	source, err := unary.Parse(dialect, body, int(s.Config.MaxBodyBytes))
	if err != nil {
		return true, err
	}
	if err := protocols.ValidateOperationInlineMedia(source.Document(), codec.Identity, s.Config.InlineMedia); err != nil {
		return true, err
	}
	x.model.unary.source = source
	return true, nil
}
func (x *requestPreparation) unaryPlan(provider *routing.Provider, targetID, model string) (*unary.Plan, error) {
	prepared, err := x.operation(provider, providerPreparationKey(provider, targetID, model), true, func() (unaryAdmission, error) {
		return x.buildUnary(targetID)
	})
	return prepared.plan, err
}

func (x *requestPreparation) unaryAdmission(provider *routing.Provider, targetID, model string) (unaryAdmission, error) {
	return x.operation(provider, providerPreparationKey(provider, targetID, model), false, func() (unaryAdmission, error) {
		return x.buildUnary(targetID)
	})
}

func (x *requestPreparation) buildUnary(targetID string) (unaryAdmission, error) {
	template, _ := x.snapshot.OperationTemplate(x.route.Slug, targetID, x.operationID)
	if template == nil {
		return unaryAdmission{}, operations.Error("target_capability", "/operation", "compiled_operation", "The selected target has no compiled native operation contract.")
	}
	clientValues := x.semantics.semanticHeaders.Values("X-Olp-Client-Contract")
	if len(clientValues) > 1 {
		return unaryAdmission{}, operations.Invalid("/client_contract", "Provide one client contract.")
	}
	client := ""
	if len(clientValues) == 1 {
		client = clientValues[0]
	}
	plan, err := template.Bind(x.model.unary.source, unary.Context{Headers: x.semantics.semanticHeaders, Query: x.semantics.semanticQuery, Route: x.model.unary.route, ClientContract: client})
	if err != nil {
		return unaryAdmission{}, err
	}
	evidence, err := x.prepareOperationGuardrails(plan)
	if err != nil {
		return unaryAdmission{guardrailDecisions: evidence}, err
	}
	return unaryAdmission{
		plan: plan, estimate: plan.Estimate(), receipt: plan.Receipt(), parameters: routing.Listed(plan.Parameters()),
		guardrailDecisions: evidence,
	}, nil
}

func (x *requestPreparation) prepareOperationGuardrails(plan *unary.Plan) ([]guardrail.Evidence, error) {
	if !x.inspection.State.Engine.HasPhase(guardrail.Input) && !x.inspection.State.Engine.HasPhase(guardrail.InputParallel) {
		return nil, nil
	}
	texts, err := plan.GuardrailInput()
	if err == nil {
		return x.inspection.OperationInput(texts)
	}
	result, unavailable := x.inspection.State.Engine.Unavailable(guardrail.Input)
	x.inspection.State.Record(result.Decisions)
	parallel, parallelErr := x.inspection.State.Engine.Unavailable(guardrail.InputParallel)
	x.inspection.State.Record(parallel.Decisions)
	evidence := guardrail.MergeEvidence(result.Decisions, parallel.Decisions)
	if unavailable != nil {
		return evidence, unavailable
	}
	return evidence, parallelErr
}

func (s *Planner) prepareUnary(ctx context.Context, x *Run) *fault.Error {
	authorize := guardrailAuthorizer(s, x)
	if e := authorize(x.Plan.Leg.Route); e != nil {
		return e
	}
	if x.Input.semantics.semanticQueryInvalid {
		return fault.InvalidRequest("invalid_request", "The query is malformed or ambiguous.", nil)
	}
	if e := x.dropIngressQuery(); e != nil {
		return e
	}
	x.bind(unaryPlanner, authorize, false)
	return s.planNamed(ctx, x)
}

// planUnary plans x.route for a registered native operation.
func (s *Planner) planUnary(ctx context.Context, x *Run) *fault.Error {
	if e := s.bindGuardrails(ctx, x); e != nil {
		return e
	}
	if e := s.CheckRouteFidelity(ctx, x.Plan.Leg.Route); e != nil {
		return e
	}
	budgetRoute := *x.Plan.Leg.Route
	budgetRoute.CallerCostExempt = x.CallerCostExempt()
	if !registry.PolicyFor(x.OperationName()).BoundedWork {
		if err := quota.UnboundedWorkLimits(x.AdmissionAuthority(x.Caller.authority), nil, nil, &budgetRoute, x.limitRoute()); err != nil {
			return err
		}
	}
	session := s.planning(x, unaryPlanning, x.Plan.Leg.Route, x.OperationName(), x.Identity.surfaceName(), "unary")
	session.unbounded = !registry.PolicyFor(x.OperationName()).BoundedWork
	options := s.selectionOptions(ctx, x)
	options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		// Decisions does not expose a provider-enforced output bound. An input
		// estimate alone cannot enforce a token or spend cap on this request.
		if !registry.PolicyFor(x.OperationName()).BoundedWork {
			if _, _, limited := p.SharedTokenQuotaFor(t.ProviderModel); limited {
				session.semantic = quota.UnboundedWorkBudget()
				return nil, session.semantic
			}
			authority := x.AdmissionAuthority(x.Caller.authority)
			if err := quota.UnboundedWorkLimits(authority, &p, nil, &budgetRoute, x.limitRoute()); err != nil {
				session.semantic = err
				return nil, err
			}
			for _, slot := range routing.SelectSlots(p, t.ProviderModel, *x.Plan.Leg.Route, x.Caller.keyID, x.OperationName(), x.Identity.surfaceName(), x.Input.mode, x.Plan.Leg.affinity) {
				if options.CredentialEligibility != nil && slot.CredentialID != nil && options.CredentialEligibility(*slot.CredentialID) != routing.Eligible {
					continue
				}
				if err := quota.UnboundedWorkLimits(authority, &p, &slot, &budgetRoute, x.limitRoute()); err != nil {
					session.semantic = err
					return nil, err
				}
			}
		}
		prepared, err := x.preparation().prepareCandidate(&p, t.ID, t.ProviderModel)
		if err != nil {
			session.semantic = err
			return nil, err
		}
		return prepared, nil
	}
	_, _, failure := session.selectPlan(ctx, options)
	return failure
}
func (s *Inference) serveUnary(w http.ResponseWriter, r *http.Request, x *Run) (*Outcome, int) {
	fail := func(e *fault.Error) (*Outcome, int) {
		if x.Accounting.dispatched && e.Status >= 500 {
			copy := *e
			copy.NoRetry = true
			e = &copy
		}
		// A cancelled client has no status to receive and nothing to read.
		if e.Status > 0 {
			fault.WriteSurfaceError(w, e, x.Identity.clientSurface())
		}
		return &Outcome{Err: e, Cancelled: e.Status == 0}, e.Status
	}
	var e *fault.Error
	x.Plan.preferences, x.lineage.priority, e = routingControls(r, x.Caller.authority.Policy)
	if e != nil {
		return fail(e)
	}
	if e = s.plan.prepareUnary(r.Context(), x); e != nil {
		return fail(e)
	}
	x.Input.estimate = requestEstimate(x)
	overall := time.Duration(x.Plan.primary.OverallTimeout) * time.Millisecond
	ctx, cancel := x.RouteContext(r.Context())
	defer cancel()
	if e = s.Gate.AwaitAdmission(ctx, x.lineage.priority); e != nil {
		return fail(e)
	}
	admitted := x.AdmissionAuthority(x.Caller.authority)
	e = s.admitCacheAware(ctx, x, &admitted, quota.KeyReservationEstimate(x.Input.estimate, s.plan.dispatchableAttempts(x)), overall, s.plan.costReservation(x, x.Caller.authority))
	if e != nil {
		return fail(e)
	}
	var result AttemptOutcome[unary.Result]
	if x.Accounting.cache.Hit() {
		s.recordCacheHit(x)
		result.Result.Body = x.Accounting.cache.Completion().Body
	} else {
		result = s.executor.runUnaryAttempts(ctx, x)
	}
	x.Accounting.cache.SetBody(result.Result.Body)
	if result.Err != nil {
		out, status := fail(result.Err)
		out.Committed, out.Cancelled = result.Committed, out.Cancelled || result.Cancelled
		return out, status
	}
	rc := http.NewResponseController(w)
	if rc.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout)) != nil {
		return fail(fault.ServerError(500, "internal_error", "The result could not be written."))
	}
	out := &Outcome{}
	x.deliverJSON(w, rc, result.Result.Body, out, s.Now)
	return out, http.StatusOK
}
