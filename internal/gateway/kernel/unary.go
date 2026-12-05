package kernel

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/routing"

	"github.com/tyk-swe/olp/internal/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/operationregistry"
	"github.com/tyk-swe/olp/internal/domain/operations"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/usage"
)

type unaryCall struct {
	source         oif.Request
	dialect        operations.Dialect
	route, surface string
}

func (s *Server) runUnaryAttempts(ctx context.Context, x *Call) attemptOutcome[unary.Result] {
	return runAttempts(ctx, s, x, attemptAdapter[unary.Result]{demand: x.attemptDemand, dispatch: func(ctx context.Context, attempt routing.Attempt, provider *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, unary.Result, *AttemptFailure) {
		return s.unaryAttempt(ctx, x, attempt, provider, slot, fact)
	}})
}

func (x *Call) OperationName() string {
	if x.operationOverride != "" {
		return x.operationOverride
	}
	if x.unary != nil {
		return x.unary.dialect.Operation.ID
	}
	return x.family.Operation()
}
func (x *Call) surfaceName() string {
	if x.unary != nil {
		return x.unary.surface
	}
	return x.family.Surface()
}

// clientSurface is the wire surface the caller speaks, which shapes error
// envelopes and credential query parameters. It can differ from surfaceName,
// the capability surface: Gemini embeddings match OpenAI embedding targets.
func (x *Call) clientSurface() string {
	if x.unary != nil && x.unary.surface == "native" {
		return "native"
	}
	if x.ingress != "" {
		return x.ingress
	}
	return x.surfaceName()
}
func (s *Server) selectUnary(x *Call, family wire.Format, dialect string, body []byte, pathModel, routeHeader string) (bool, error) {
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
	route, exists := x.request.release.Snapshot().LookupRoute(model)
	// The native Gemini embedding methods exist only on strict routes, and the
	// parser that takes any other request cannot read their bodies, so an
	// unknown or transformed route is refused here with its own error.
	nativeOnly := family == wire.GeminiEmbeddings || family == wire.GeminiEmbeddingsBatch
	serving := operationregistry.PolicyFor(family.Operation()).TransformedUnary
	if !explicit && !nativeOnly && !serving && (!exists || !route.Fidelity.Strict()) {
		return false, nil
	}
	if !exists {
		return true, fault.ModelNotFound(model)
	}
	x.Route = &route
	if !x.Strict() && !serving {
		return true, operations.Error("target_capability", "/route", "strict_native_operation", "Registered native operation endpoints require a strict route.")
	}
	codec, ok := operationregistry.Lookup(dialect)
	if !ok {
		return true, operations.Error("target_capability", "/dialect", "registered_dialect", "The native dialect is not registered.")
	}
	surface := family.Surface()
	if explicit {
		surface = "native"
	}
	// Classify before the body can fail to parse: a malformed request is still
	// this dialect's operation on its native surface in the terminal envelope.
	x.unary = &unaryCall{dialect: codec, route: model, surface: surface}
	x.mode = "unary"
	source, err := unary.Parse(dialect, body, int(s.Config.MaxBodyBytes))
	if err != nil {
		return true, err
	}
	if err := protocols.ValidateOperationInlineMedia(source.Document(), codec.Identity, s.Config.InlineMedia); err != nil {
		return true, err
	}
	x.unary.source = source
	return true, nil
}
func (x *Call) unaryPlan(provider *routing.Provider, targetID, model string) (*unary.Plan, error) {
	prepared, err := x.preparation().operation(providerPreparationKey(provider, targetID, model), true, func() (unaryAdmission, error) {
		return x.buildUnary(targetID)
	})
	return prepared.plan, err
}

func (x *Call) unaryAdmission(provider *routing.Provider, targetID, model string) (unaryAdmission, error) {
	return x.preparation().operation(providerPreparationKey(provider, targetID, model), false, func() (unaryAdmission, error) {
		return x.buildUnary(targetID)
	})
}

func (x *Call) buildUnary(targetID string) (unaryAdmission, error) {
	template, _ := x.Snapshot().OperationTemplate(x.Route.Slug, targetID, x.OperationName())
	if template == nil {
		return unaryAdmission{}, operations.Error("target_capability", "/operation", "compiled_operation", "The selected target has no compiled native operation contract.")
	}
	clientValues := x.semanticHeaders.Values("X-Olp-Client-Contract")
	if len(clientValues) > 1 {
		return unaryAdmission{}, operations.Invalid("/client_contract", "Provide one client contract.")
	}
	client := ""
	if len(clientValues) == 1 {
		client = clientValues[0]
	}
	plan, err := template.Bind(x.unary.source, unary.Context{Headers: x.semanticHeaders, Query: x.semanticQuery, Route: x.unary.route, ClientContract: client})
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

func (x *Call) prepareOperationGuardrails(plan *unary.Plan) ([]guardrailpolicy.Evidence, error) {
	if !x.guard.engine.HasPhase(guardrailpolicy.Input) && !x.guard.engine.HasPhase(guardrailpolicy.InputParallel) {
		return nil, nil
	}
	texts, err := plan.GuardrailInput()
	if err == nil {
		evidence, failure := x.inspectOperationInput(texts)
		x.guard.record(evidence)
		return evidence, failure
	}
	result, unavailable := x.guard.engine.Unavailable(guardrailpolicy.Input)
	x.guard.record(result.Decisions)
	parallel, parallelErr := x.guard.engine.Unavailable(guardrailpolicy.InputParallel)
	x.guard.record(parallel.Decisions)
	evidence := guardrailpolicy.MergeEvidence(result.Decisions, parallel.Decisions)
	if unavailable != nil {
		return evidence, unavailable
	}
	return evidence, parallelErr
}

func (s *Server) prepareUnary(ctx context.Context, x *Call) *fault.Error {
	authorize := guardrailAuthorizer(s, x)
	if e := authorize(x.Route); e != nil {
		return e
	}
	if x.semanticQueryInvalid {
		return fault.InvalidRequest("invalid_request", "The query is malformed or ambiguous.", nil)
	}
	if e := x.dropIngressQuery(); e != nil {
		return e
	}
	x.bind(unaryPlanner, authorize, false)
	return s.planNamed(ctx, x)
}

// planUnary plans x.route for a registered native operation.
func (s *Server) planUnary(ctx context.Context, x *Call) *fault.Error {
	if e := s.bindGuardrails(ctx, x); e != nil {
		return e
	}
	if e := s.CheckRouteFidelity(ctx, x.Route); e != nil {
		return e
	}
	budgetRoute := *x.Route
	budgetRoute.CallerCostExempt = x.callerCostExempt()
	if !operationregistry.PolicyFor(x.OperationName()).BoundedWork {
		if err := UnboundedWorkLimits(x.AdmissionAuthority(x.authority), nil, nil, &budgetRoute, x.limitRoute()); err != nil {
			return err
		}
	}
	session := s.planning(x, unaryPlanning, x.Route, x.OperationName(), x.surfaceName(), "unary")
	session.unbounded = !operationregistry.PolicyFor(x.OperationName()).BoundedWork
	options := s.selectionOptions(ctx, x)
	options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		// Decisions does not expose a provider-enforced output bound. An input
		// estimate alone cannot enforce a token or spend cap on this request.
		if !operationregistry.PolicyFor(x.OperationName()).BoundedWork {
			if _, _, limited := p.SharedTokenQuotaFor(t.ProviderModel); limited {
				session.semantic = unboundedWorkBudget()
				return nil, session.semantic
			}
			authority := x.AdmissionAuthority(x.authority)
			if err := UnboundedWorkLimits(authority, &p, nil, &budgetRoute, x.limitRoute()); err != nil {
				session.semantic = err
				return nil, err
			}
			for _, slot := range routing.SelectSlots(p, t.ProviderModel, *x.Route, x.keyID, x.OperationName(), x.surfaceName(), x.mode, x.affinity) {
				if options.CredentialEligibility != nil && slot.CredentialID != nil && options.CredentialEligibility(*slot.CredentialID) != routing.Eligible {
					continue
				}
				if err := UnboundedWorkLimits(authority, &p, &slot, &budgetRoute, x.limitRoute()); err != nil {
					session.semantic = err
					return nil, err
				}
			}
		}
		prepared, err := x.prepareCandidate(&p, t.ID, t.ProviderModel)
		if err != nil {
			session.semantic = err
			return nil, err
		}
		return prepared, nil
	}
	_, _, failure := session.selectPlan(ctx, options)
	return failure
}
func (s *Server) serveUnary(w http.ResponseWriter, r *http.Request, x *Call) (*Outcome, int) {
	fail := func(e *fault.Error) (*Outcome, int) {
		if x.dispatched && e.Status >= 500 {
			copy := *e
			copy.NoRetry = true
			e = &copy
		}
		// A cancelled client has no status to receive and nothing to read.
		if e.Status > 0 {
			fault.WriteSurfaceError(w, e, x.clientSurface())
		}
		return &Outcome{Err: e, Cancelled: e.Status == 0}, e.Status
	}
	var e *fault.Error
	x.preferences, x.priority, e = routingControls(r, x.authority.Policy)
	if e != nil {
		return fail(e)
	}
	if e = s.prepareUnary(r.Context(), x); e != nil {
		return fail(e)
	}
	x.estimate = requestEstimate(x)
	overall := time.Duration(x.primary.OverallTimeout) * time.Millisecond
	ctx, cancel := x.routeContext(r.Context())
	defer cancel()
	if e = s.Gate.AwaitAdmission(ctx, x.priority); e != nil {
		return fail(e)
	}
	admitted := x.AdmissionAuthority(x.authority)
	e = s.admitCacheAware(ctx, x, &admitted, quota.KeyReservationEstimate(x.estimate, s.dispatchableAttempts(x)), overall, s.costReservation(x, x.authority))
	if e != nil {
		return fail(e)
	}
	var result attemptOutcome[unary.Result]
	if x.cacheHit() {
		s.recordCacheHit(x)
		result.result.Body = x.cache.entry.Body
	} else {
		result = runAttempts(ctx, s, x, attemptAdapter[unary.Result]{demand: x.attemptDemand, dispatch: func(ctx context.Context, a routing.Attempt, p *routing.Provider, slot routing.Slot, fact events.AttemptFact) (events.AttemptFact, unary.Result, *AttemptFailure) {
			return s.unaryAttempt(ctx, x, a, p, slot, fact)
		}})
	}
	if x.cache != nil && !x.cacheHit() {
		x.cache.body = result.result.Body
	}
	if result.err != nil {
		out, status := fail(result.err)
		out.Committed, out.Cancelled = result.committed, out.Cancelled || result.cancelled
		return out, status
	}
	rc := http.NewResponseController(w)
	if rc.SetWriteDeadline(time.Now().Add(fault.ResponseWriteTimeout)) != nil {
		return fail(fault.ServerError(500, "internal_error", "The result could not be written."))
	}
	w.Header().Set("Content-Type", "application/json")
	x.ResponseHeaders(w.Header(), false)
	w.WriteHeader(http.StatusOK)
	out := &Outcome{Committed: true}
	fact := &x.facts[len(x.facts)-1]
	fact.Committed = true
	if fact.Interaction != nil {
		fact.Interaction.ClientState = usage.ClientPartial
	}
	_, err := w.Write(result.result.Body)
	if err == nil {
		err = rc.Flush()
	}
	if err != nil {
		out.Err = (&AttemptFailure{class: ClassCancelled}).Fault()
		out.Cancelled = true
	} else {
		x.Delivered(s.Now())
		if fact.Interaction != nil {
			fact.Interaction.ClientState = usage.ClientTerminal
		}
	}
	return out, http.StatusOK
}
