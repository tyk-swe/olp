package kernel

import (
	"bytes"
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/ids"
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

func (s *Inference) selectUnary(x *Run, family wire.Format, dialectOverride string, body []byte, pathModel, routeHeader string) (bool, oif.Document, error) {
	explicit := dialectOverride != ""
	dialect := cmp.Or(dialectOverride, registry.UnaryDialect(family))
	if dialect == "" {
		return false, oif.Document{}, nil
	}
	model := pathModel
	if family == wire.Search && !explicit {
		// Perplexity Search has no model field; the route arrives by header.
		if routeHeader == "" {
			return true, oif.Document{}, fault.InvalidRequest("missing_required_parameter", "X-OLP-Route must name a search route.", nil)
		}
		model = routeHeader
	}
	var parsedDoc oif.Document
	if model == "" {
		if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
			if doc, err := oif.ParseJSON(body, oif.Limits{MaxBytes: int(s.Config.MaxBodyBytes)}); err == nil {
				parsedDoc = doc
				if v, ok := doc.Root().Lookup("model"); ok && v.Kind() == oif.String {
					model, _ = v.Text()
				}
			}
		}
	}
	route, suffix, exists := x.Identity.release.Snapshot().ResolveRoute(model)
	if exists && ids.IsWildcardRouteSlug(route.Slug) && suffix == "" {
		exists = false
	}
	// The native Gemini embedding methods exist only on strict routes, and the
	// parser that takes any other request cannot read their bodies, so an
	// unknown or transformed route is refused here with its own error.
	nativeOnly := family == wire.GeminiEmbeddings || family == wire.GeminiEmbeddingsBatch
	serving := registry.PolicyFor(family.Operation()).TransformedUnary
	if !explicit && !nativeOnly && !serving && (!exists || !route.Fidelity.Strict()) {
		return false, parsedDoc, nil
	}
	if !exists {
		return true, oif.Document{}, fault.ModelNotFound(model)
	}
	x.Plan.Leg.Route = &route
	x.Plan.Leg.modelSuffix = suffix
	if !x.Plan.Strict() && !serving {
		return true, oif.Document{}, operations.Error("target_capability", "/route", "strict_native_operation", "Registered native operation endpoints require a strict route.")
	}
	codec, ok := registry.Lookup(dialect)
	if !ok {
		return true, oif.Document{}, operations.Error("target_capability", "/dialect", "registered_dialect", "The native dialect is not registered.")
	}
	x.model.unary = &unaryCall{dialect: codec, route: model}
	x.Input.mode = "unary"
	var source oif.Request
	var err error
	if parsedDoc.Valid() {
		source, err = unary.ParseDocument(dialect, parsedDoc)
	} else {
		source, err = unary.Parse(dialect, body, int(s.Config.MaxBodyBytes))
	}
	if err != nil {
		return true, oif.Document{}, err
	}
	if err := protocols.ValidateOperationInlineMedia(source.Document(), codec.Identity, s.Config.InlineMedia); err != nil {
		return true, oif.Document{}, err
	}
	x.model.unary.source = source
	return true, oif.Document{}, nil
}
func (x *requestPreparation) unaryPlan(provider *routing.Provider, targetID, model string) (*unary.Plan, error) {
	prepared, err := x.operation(provider, providerPreparationKey(provider, targetID, model), true, func() (unaryAdmission, error) {
		return x.buildUnary(provider, targetID, model)
	})
	return prepared.plan, err
}

func (x *requestPreparation) unaryAdmission(provider *routing.Provider, targetID, model string) (unaryAdmission, error) {
	return x.operation(provider, providerPreparationKey(provider, targetID, model), false, func() (unaryAdmission, error) {
		return x.buildUnary(provider, targetID, model)
	})
}

func (x *requestPreparation) buildUnary(provider *routing.Provider, targetID, model string) (unaryAdmission, error) {
	template, _ := x.snapshot.OperationTemplate(x.route, targetID, x.operationID)
	if template == nil && ids.IsWildcardRouteSlug(x.route.Slug) && provider != nil {
		compiled, err := unary.Compile(unary.Config{Provider: provider.Connector(), ProviderID: provider.ID, RevisionID: provider.RevisionID, Model: model, Operation: x.operationID, AllowProviderFetchedDocuments: x.route.ProviderFetchedDocuments})
		if err != nil {
			return unaryAdmission{}, err
		}
		template = compiled
	}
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
	x.bindPrimaryRoute(s.planUnary, authorize, false)
	return s.planNamed(ctx, x)
}

// planUnary plans x.route for a registered native operation.
func (s *Planner) planUnary(ctx context.Context, x *Run) *fault.Error {
	if e := s.inference.bindGuardrails(ctx, x); e != nil {
		return e
	}
	if e := s.CheckRouteFidelity(ctx, x.Plan.Leg.Route); e != nil {
		return e
	}
	session := planningSession{
		kind: unaryPlanning, operation: x.OperationName(), surface: x.Identity.surfaceName(), mode: "unary",
		unbounded: !registry.PolicyFor(x.OperationName()).BoundedWork,
	}
	options := s.selectionOptions(ctx, x)
	options.Prepare = func(p routing.Provider, t routing.Target) (*routing.CandidatePreparation, error) {
		prepared, err := x.preparation().prepareCandidate(&p, t.ID, t.ProviderModel)
		if err != nil {
			session.preparationErr = err
			return nil, err
		}
		return prepared, nil
	}
	return s.selectLeg(ctx, x, &session, options)
}

func (s *Inference) serveUnary(w http.ResponseWriter, r *http.Request, x *Run) (*Outcome, int) {
	fail := func(e *fault.Error) (*Outcome, int) {
		if x.Accounting.dispatched && e.Status >= 500 {
			copy := *e
			copy.NoRetry = true
			e = &copy
		}
		// A cancelled client has no status to receive and nothing to read.
		surface := x.Identity.clientSurface()
		if e.Status > 0 {
			x.WriteSurfaceError(w, e, surface)
		}
		return &Outcome{Err: e, Cancelled: e.Status == 0}, e.SurfaceStatus(surface)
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
	admitted := x.admissionLimits(x.Caller.authority)
	e = s.admitCacheAware(ctx, x, admitted, quota.KeyReservationEstimate(x.Input.estimate, s.plan.dispatchableAttempts(x)), overall, s.plan.costReservation(x, admitted))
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
